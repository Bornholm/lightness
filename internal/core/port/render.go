package port

import "context"

// Screenshot asks for a picture of a page.
type Screenshot struct {
	// URL is the page to load.
	URL string
	// Width and Height size the window, in CSS pixels.
	Width  int
	Height int
	// FullPage takes the whole page instead of the window.
	FullPage bool
}

// PrintOptions asks for a PDF of a page.
type PrintOptions struct {
	URL string
	// PaperWidth and PaperHeight are lengths with their unit, "210mm".
	// Empty for both lets the page decide with its CSS @page size.
	PaperWidth  string
	PaperHeight string
	Landscape   bool
}

// Renderer loads pages in a browser and returns what it made of them.
type Renderer interface {
	// Screenshot returns a PNG picture.
	Screenshot(ctx context.Context, shot Screenshot) ([]byte, error)
	// Print returns a PDF document.
	Print(ctx context.Context, options PrintOptions) ([]byte, error)
}
