// Package gotenberg renders pages with a Gotenberg service: its Chromium
// loads the page by its address and returns a screenshot or a PDF.
package gotenberg

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"

	"github.com/pkg/errors"

	"github.com/bornholm/lightness/internal/core/port"
)

// MaxOutput bounds what one rendering returns, as much as an extension
// may write in one file.
const MaxOutput = 16 << 20

// ErrRender is a refusal of Gotenberg: the page did not load, or took too
// long.
var ErrRender = errors.New("the rendering failed")

// Client calls one Gotenberg.
type Client struct {
	// URL is the base address of Gotenberg.
	URL    string
	Client *http.Client
}

var _ port.Renderer = (*Client)(nil)

func (c *Client) Screenshot(ctx context.Context, shot port.Screenshot) ([]byte, error) {
	fields := map[string]string{
		"url":    shot.URL,
		"format": "png",
		// The page may fetch nothing, but its fonts and pictures come with
		// it: the capture waits until they have loaded.
		"skipNetworkIdleEvent": "false",
	}

	if shot.Width > 0 {
		fields["width"] = strconv.Itoa(shot.Width)
	}

	if shot.Height > 0 {
		fields["height"] = strconv.Itoa(shot.Height)
	}

	if !shot.FullPage {
		fields["clip"] = "true"
	}

	return c.post(ctx, "/forms/chromium/screenshot/url", fields)
}

func (c *Client) Print(ctx context.Context, options port.PrintOptions) ([]byte, error) {
	fields := map[string]string{
		"url":                  options.URL,
		"printBackground":      "true",
		"skipNetworkIdleEvent": "false",
	}

	if options.PaperWidth != "" && options.PaperHeight != "" {
		fields["paperWidth"] = options.PaperWidth
		fields["paperHeight"] = options.PaperHeight
	} else {
		// The @page rule of the page decides; without one, A4 rather than
		// the Letter of Chromium.
		fields["preferCssPageSize"] = "true"
		fields["paperWidth"] = "210mm"
		fields["paperHeight"] = "297mm"
	}

	if options.Landscape {
		fields["landscape"] = "true"
	}

	if options.WaitForSelector != "" {
		fields["waitForSelector"] = options.WaitForSelector
	}

	return c.post(ctx, "/forms/chromium/convert/url", fields)
}

func (c *Client) post(ctx context.Context, route string, fields map[string]string) ([]byte, error) {
	var body bytes.Buffer

	form := multipart.NewWriter(&body)
	for name, value := range fields {
		if err := form.WriteField(name, value); err != nil {
			return nil, errors.WithStack(err)
		}
	}

	if err := form.Close(); err != nil {
		return nil, errors.WithStack(err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.URL, "/")+route, &body)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	req.Header.Set("Content-Type", form.FormDataContentType())

	client := c.Client
	if client == nil {
		client = http.DefaultClient
	}

	res, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, errors.WithStack(ctx.Err())
		}

		// Unreachable: a failed rendering, not a fault of lightness.
		return nil, errors.Wrap(ErrRender, "the rendering service could not be reached")
	}
	defer func() { _ = res.Body.Close() }()

	if res.StatusCode != http.StatusOK {
		// The body may quote the address, which holds a token: only the
		// status is kept.
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<16))

		return nil, errors.WithStack(fmt.Errorf("%w: HTTP %d", ErrRender, res.StatusCode))
	}

	data, err := io.ReadAll(io.LimitReader(res.Body, MaxOutput+1))
	if err != nil {
		return nil, errors.WithStack(err)
	}

	if len(data) > MaxOutput {
		return nil, errors.WithStack(fmt.Errorf("%w: the output is larger than %d MiB", ErrRender, MaxOutput>>20))
	}

	return data, nil
}
