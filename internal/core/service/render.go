package service

import (
	"context"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/pkg/errors"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
)

const (
	// renderTTL is how long the token of a rendering stays valid: it is
	// revoked as soon as the rendering ends anyway.
	renderTTL = 2 * time.Minute
	// maxRenderSide bounds the window of a screenshot, in CSS pixels.
	maxRenderSide = 4096
	// maxRenders bounds the renderings that run at once on the instance.
	maxRenders = 4
)

// RenderKind is what a rendering makes of a page.
type RenderKind string

const (
	RenderScreenshot RenderKind = "screenshot"
	RenderPDF        RenderKind = "pdf"
)

// RenderRequest names a published page of a workspace and what to make of
// it.
type RenderRequest struct {
	Kind RenderKind `json:"kind"`
	Path string     `json:"path"`
	// Width and Height size the window of a screenshot, 1280×800 when
	// left out.
	Width  int `json:"width"`
	Height int `json:"height"`
	// FullPage takes the whole page instead of the window.
	FullPage bool `json:"full_page"`
	// Paper is a size of a PDF: A4, A3, A5, Letter or Legal. Empty lets
	// the page decide with its CSS @page size, A4 when it says nothing.
	Paper     string `json:"paper"`
	Landscape bool   `json:"landscape"`
}

// papers are the sizes of a PDF, portrait.
var papers = map[string][2]string{
	"a3":     {"297mm", "420mm"},
	"a4":     {"210mm", "297mm"},
	"a5":     {"148mm", "210mm"},
	"letter": {"8.5in", "11in"},
	"legal":  {"8.5in", "14in"},
}

// RenderResult is what a rendering made.
type RenderResult struct {
	MediaType string
	Data      []byte
}

// ErrRenderInvalid is a request the service does not render.
var ErrRenderInvalid = errors.New("invalid rendering request")

// ErrNotPublished names a page that is not among the published files.
var ErrNotPublished = errors.New("is not among the published files: publish it first")

// ErrRenderUnavailable says the instance has no service to render pages.
var ErrRenderUnavailable = errors.New("no rendering service is configured on this instance")

// Renders has a browser outside the instance take screenshots of the
// published pages of a workspace, or print them to PDF. The browser loads
// the page by an address of the preview, with a token given for this
// rendering alone and revoked when it ends: it reaches the files the person
// may read, and nothing else.
type Renders struct {
	Previews   *Previews
	Workspaces *Workspaces
	Renderer   port.Renderer
	// CallbackURL is where the browser reaches the instance.
	CallbackURL string
	// Timeout bounds one rendering.
	Timeout time.Duration

	once  sync.Once
	slots chan struct{}
}

// Available tells whether the instance can render pages.
func (r *Renders) Available() bool {
	return r != nil && r.Renderer != nil && r.CallbackURL != ""
}

func (r *Renders) acquire(ctx context.Context) (func(), error) {
	r.once.Do(func() { r.slots = make(chan struct{}, maxRenders) })

	select {
	case r.slots <- struct{}{}:
		return func() { <-r.slots }, nil
	case <-ctx.Done():
		return nil, errors.WithStack(ctx.Err())
	}
}

func (req *RenderRequest) check() error {
	switch req.Kind {
	case RenderScreenshot:
		if req.Width == 0 {
			req.Width = 1280
		}

		if req.Height == 0 {
			req.Height = 800
		}

		if req.Width < 1 || req.Height < 1 || req.Width > maxRenderSide || req.Height > maxRenderSide {
			return errors.Wrapf(ErrRenderInvalid, "the window must be between 1 and %d pixels a side", maxRenderSide)
		}
	case RenderPDF:
		if req.Paper != "" {
			if _, ok := papers[strings.ToLower(req.Paper)]; !ok {
				return errors.Wrap(ErrRenderInvalid, "the paper is one of A3, A4, A5, Letter and Legal")
			}
		}
	default:
		return errors.Wrap(ErrRenderInvalid, "the kind is screenshot or pdf")
	}

	lower := strings.ToLower(req.Path)
	if !strings.HasSuffix(lower, ".html") && !strings.HasSuffix(lower, ".htm") && !strings.HasSuffix(lower, ".svg") {
		return errors.Wrap(ErrRenderInvalid, "only an HTML page or an SVG picture is rendered")
	}

	return nil
}

// Render makes a screenshot or a PDF of a published page of a workspace.
// The principal must hold an active extension with the capability render.
func (r *Renders) Render(ctx context.Context, principal *Principal, workspaceID string, req RenderRequest) (*RenderResult, error) {
	if !r.Available() {
		return nil, errors.WithStack(ErrRenderUnavailable)
	}

	path, err := NormalizePath(req.Path)
	if err != nil {
		return nil, errors.Wrap(ErrRenderInvalid, "the path is not a path of the workspace")
	}

	req.Path = path

	if err := req.check(); err != nil {
		return nil, err
	}

	workspace, err := r.Workspaces.Get(ctx, principal, workspaceID)
	if err != nil {
		return nil, err
	}

	manifest, err := r.Workspaces.Manifest(ctx, workspace)
	if err != nil {
		return nil, err
	}

	if entry, ok := manifest[path]; !ok || entry.Dir {
		return nil, errors.Wrapf(ErrNotPublished, "%s", path)
	}

	grant, err := r.Previews.issue(ctx, principal, workspace, model.CapabilityRender, renderTTL)
	if err != nil {
		return nil, err
	}
	defer r.Previews.Revoke(grant.Token)

	release, err := r.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

	timeout := r.Timeout
	if timeout <= 0 {
		timeout = time.Minute
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	address := strings.TrimRight(r.CallbackURL, "/") + "/preview/" + grant.Token + "/" + escapePath(path)

	if req.Kind == RenderScreenshot {
		data, err := r.Renderer.Screenshot(ctx, port.Screenshot{URL: address, Width: req.Width, Height: req.Height, FullPage: req.FullPage})
		if err != nil {
			return nil, err
		}

		return &RenderResult{MediaType: "image/png", Data: data}, nil
	}

	options := port.PrintOptions{URL: address, Landscape: req.Landscape}
	if size, ok := papers[strings.ToLower(req.Paper)]; ok {
		options.PaperWidth, options.PaperHeight = size[0], size[1]
	}

	data, err := r.Renderer.Print(ctx, options)
	if err != nil {
		return nil, err
	}

	return &RenderResult{MediaType: "application/pdf", Data: data}, nil
}

// escapePath escapes each segment of a workspace path for an address.
func escapePath(path string) string {
	segments := strings.Split(path, "/")
	for i, segment := range segments {
		segments[i] = url.PathEscape(segment)
	}

	return strings.Join(segments, "/")
}
