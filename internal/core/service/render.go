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
	// DefaultRenderTimeout bounds a rendering, the wait for a free slot
	// included, when Timeout is not set.
	DefaultRenderTimeout = time.Minute
	// maxRenderSide bounds the window of a screenshot, in CSS pixels.
	maxRenderSide = 4096
	// maxRenders bounds the renderings that run at once on the instance.
	maxRenders = 4
	// MaxRendersPerUser bounds those of one person: the others are refused
	// at once, so one agent cannot hold every slot.
	MaxRendersPerUser = 2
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

// ErrRenderBusy refuses a rendering while the person has too many running.
var ErrRenderBusy = errors.New("too many renderings are running for this person")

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

	mu      sync.Mutex
	running map[string]int
}

// Available tells whether the instance can render pages.
func (r *Renders) Available() bool {
	return r != nil && r.Renderer != nil && r.CallbackURL != ""
}

func (r *Renders) timeout() time.Duration {
	if r.Timeout > 0 {
		return r.Timeout
	}

	return DefaultRenderTimeout
}

// acquire takes a slot of the person, refused at once past
// MaxRendersPerUser, then a slot of the instance, waited for until ctx ends.
func (r *Renders) acquire(ctx context.Context, userID string) (func(), error) {
	r.once.Do(func() { r.slots = make(chan struct{}, maxRenders) })

	r.mu.Lock()
	if r.running == nil {
		r.running = map[string]int{}
	}

	if r.running[userID] >= MaxRendersPerUser {
		r.mu.Unlock()

		return nil, errors.WithStack(ErrRenderBusy)
	}

	r.running[userID]++
	r.mu.Unlock()

	leave := func() {
		r.mu.Lock()
		defer r.mu.Unlock()

		if r.running[userID]--; r.running[userID] <= 0 {
			delete(r.running, userID)
		}
	}

	select {
	case r.slots <- struct{}{}:
		// Both may be ready at once: a slot taken past the deadline is
		// given back.
		if err := ctx.Err(); err != nil {
			<-r.slots
			leave()

			return nil, errors.WithStack(err)
		}

		return func() { <-r.slots; leave() }, nil
	case <-ctx.Done():
		leave()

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

	// Refused at once without the capability, before anything is read.
	ok, err := r.Previews.allowed(ctx, principal, workspace, model.CapabilityRender)
	if err != nil {
		return nil, err
	}

	if !ok {
		return nil, errors.WithStack(&ForbiddenError{
			Kind: model.ResourceExtension, ID: model.CapabilityRender,
			Decision: model.Decision{Reason: model.DecisionRoleNotAllowed},
		})
	}

	manifest, err := r.Workspaces.Manifest(ctx, workspace)
	if err != nil {
		return nil, err
	}

	if entry, ok := manifest[path]; !ok || entry.Dir {
		return nil, errors.Wrapf(ErrNotPublished, "%s", path)
	}

	// The timeout bounds the wait for a slot and the rendering together.
	ctx, cancel := context.WithTimeout(ctx, r.timeout())
	defer cancel()

	release, err := r.acquire(ctx, principal.User.ID)
	if err != nil {
		return nil, err
	}
	defer release()

	// The token is given once the slot is held, and outlives the rendering
	// a little: it is revoked as soon as the rendering ends anyway.
	grant, err := r.Previews.issue(ctx, principal, workspace, model.CapabilityRender, r.timeout()+30*time.Second)
	if err != nil {
		return nil, err
	}
	defer r.Previews.Revoke(grant.Token)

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

// PageRequest is a page no workspace holds, and how to print it.
type PageRequest struct {
	HTML []byte
	// Paper and Landscape are those of RenderRequest.
	Paper     string
	Landscape bool
	// WaitFor is a CSS selector the browser waits for before it prints.
	WaitFor string
}

// MaxPageBytes bounds a page printed from memory: the standard input a
// command of the shell hands over.
const MaxPageBytes = 4 << 20

// PrintPage prints to PDF a page the principal hands over, such as the
// output of amatl. The browser loads it by an address of the preview that
// serves this page alone, under the policy of every preview: its scripts
// run, but reach no network. The right to the tool was checked by the
// caller; the renderings of the person are bounded as the others.
func (r *Renders) PrintPage(ctx context.Context, principal *Principal, req PageRequest) (*RenderResult, error) {
	switch {
	case !r.Available():
		return nil, errors.WithStack(ErrRenderUnavailable)
	case len(req.HTML) == 0:
		return nil, errors.Wrap(ErrRenderInvalid, "the page is empty")
	case len(req.HTML) > MaxPageBytes:
		return nil, errors.Wrapf(ErrRenderInvalid, "the page is larger than %d MiB", MaxPageBytes>>20)
	case len(req.WaitFor) > 256 || strings.ContainsAny(req.WaitFor, "\x00\n\r"):
		return nil, errors.Wrap(ErrRenderInvalid, "the selector to wait for is a CSS selector of 256 characters at most, on one line")
	}

	size, sized := papers[strings.ToLower(req.Paper)]
	if req.Paper != "" && !sized {
		return nil, errors.Wrap(ErrRenderInvalid, "the paper is one of A3, A4, A5, Letter and Legal")
	}

	ctx, cancel := context.WithTimeout(ctx, r.timeout())
	defer cancel()

	release, err := r.acquire(ctx, principal.User.ID)
	if err != nil {
		return nil, err
	}
	defer release()

	token, err := r.Previews.issuePage(req.HTML, r.timeout()+30*time.Second)
	if err != nil {
		return nil, err
	}
	defer r.Previews.Revoke(token)

	options := port.PrintOptions{
		URL:       strings.TrimRight(r.CallbackURL, "/") + "/preview/" + token + "/index.html",
		Landscape: req.Landscape, WaitForSelector: req.WaitFor,
	}
	if sized {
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
