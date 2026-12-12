// Command render-pdf is the reference server plugin of lightness: the tool
// documents.render_pdf turns the Markdown it receives into a PDF.
//
// It is plain Go, reads no file, opens no connection and declares no
// external effect: the PDF goes back to the server, which offers to save it
// in the workspace.
package main

import (
	"context"
	"strings"
	"time"
	"unicode"

	"github.com/bornholm/lightness/sdk/plugin"
	"github.com/pkg/errors"
)

const maxMarkdownBytes = 1 << 20

func main() {
	plugin.Serve(tool())
}

func tool() plugin.Tool {
	sizes := make([]any, 0, len(PageSizes))
	for _, s := range PageSizes {
		sizes = append(sizes, s)
	}

	return plugin.Tool{
		Name:        "documents.render_pdf",
		Description: "Renders a Markdown document (headings, paragraphs, lists, bold, italic, code, simple tables) as a PDF file.",
		Input: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"markdown": map[string]any{
					"type":        "string",
					"description": "The Markdown content of the document.",
					"maxLength":   maxMarkdownBytes,
				},
				"title": map[string]any{
					"type":        "string",
					"description": "Title printed at the top of the first page and stored in the PDF metadata.",
					"maxLength":   200,
				},
				"page_size": map[string]any{
					"type":        "string",
					"description": "Page format. A4 when left out.",
					"enum":        sizes,
				},
			},
			"required":             []any{"markdown"},
			"additionalProperties": false,
		},
		Output: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"file":  map[string]any{"type": "string"},
				"pages": map[string]any{"type": "integer", "minimum": 1},
				"bytes": map[string]any{"type": "integer", "minimum": 1},
			},
			"required": []any{"file", "pages", "bytes"},
		},
		Timeout:        30 * time.Second,
		MaxInputBytes:  maxMarkdownBytes + 4096,
		MaxOutputBytes: 32 << 20,
		Handler:        handle,
	}
}

type arguments struct {
	Markdown string `json:"markdown"`
	Title    string `json:"title"`
	PageSize string `json:"page_size"`
}

func handle(ctx context.Context, call plugin.Call) (plugin.Result, error) {
	var args arguments
	if err := call.Bind(&args); err != nil {
		return plugin.Result{}, err
	}

	type rendered struct {
		pdf   []byte
		pages int
		err   error
	}
	done := make(chan rendered, 1)

	go func() {
		pdf, pages, err := Render(args.Markdown, strings.TrimSpace(args.Title), args.PageSize)
		done <- rendered{pdf, pages, err}
	}()

	var out rendered
	select {
	case <-ctx.Done():
		return plugin.Result{}, errors.New("canceled")
	case out = <-done:
	}
	if out.err != nil {
		return plugin.Result{}, out.err
	}

	name := fileName(args.Title)

	result, err := plugin.JSON(map[string]any{"file": name, "pages": out.pages, "bytes": len(out.pdf)})
	if err != nil {
		return plugin.Result{}, err
	}
	result.Files = []plugin.File{{Name: name, MediaType: "application/pdf", Content: out.pdf}}

	return result, nil
}

// fileName derives the name of the PDF from the title: letters, digits and
// dashes, accents kept.
func fileName(title string) string {
	var b strings.Builder
	dash := false

	for _, r := range strings.TrimSpace(title) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
			dash = false
		case !dash && b.Len() > 0:
			b.WriteByte('-')
			dash = true
		}
		if b.Len() >= 80 {
			break
		}
	}

	name := strings.Trim(b.String(), "-")
	if name == "" {
		name = "document"
	}

	return name + ".pdf"
}
