package knowledge

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

// ErrNoTextLayer reports a PDF without any text to extract, such as a scan.
var ErrNoTextLayer = errors.Wrap(port.ErrKnowledgeNoText, "the PDF has no text layer")

// maxPlainText bounds what a converter reads of a text file.
const maxPlainText = 64 << 20

// textConverter turns a plain text file into Markdown: a heading with the
// file name, then the text, where no line can be read as a heading.
type textConverter struct{}

func (textConverter) SupportedExtensions() []string { return []string{".txt"} }

func (textConverter) Convert(_ context.Context, filename string, r io.Reader) (io.ReadCloser, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxPlainText))
	if err != nil {
		return nil, errors.WithStack(err)
	}

	var out strings.Builder

	fmt.Fprintf(&out, "# %s\n\n", title(filename))
	writeProse(&out, strings.ToValidUTF8(string(data), ""))

	return io.NopCloser(strings.NewReader(out.String())), nil
}

// pdfConverter turns a PDF with a text layer into Markdown, one section per
// page, with the local pdftotext binary from poppler. Nothing leaves the
// machine.
type pdfConverter struct {
	binary string
}

// newPDFConverter returns nil when pdftotext is not installed.
func newPDFConverter() *pdfConverter {
	binary, err := exec.LookPath("pdftotext")
	if err != nil {
		return nil
	}

	return &pdfConverter{binary: binary}
}

func (c *pdfConverter) SupportedExtensions() []string { return []string{".pdf"} }

func (c *pdfConverter) Convert(ctx context.Context, filename string, r io.Reader) (io.ReadCloser, error) {
	file, err := os.CreateTemp("", "lightness-kb-*.pdf")
	if err != nil {
		return nil, errors.WithStack(err)
	}
	defer os.Remove(file.Name())

	_, err = io.Copy(file, r)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, errors.WithStack(err)
	}

	var stderr bytes.Buffer

	// A small PDF may hold far more text than its size: the output stops
	// the command past the bound of a text file.
	stdout := &boundedBuffer{max: maxPlainText}

	// pdftotext separates the pages with form feeds, which keeps the
	// pages of the document as sections.
	cmd := exec.CommandContext(ctx, c.binary, "-enc", "UTF-8", "-q", file.Name(), "-")
	cmd.Stdout, cmd.Stderr = stdout, &stderr

	if err := cmd.Run(); err != nil {
		if stdout.full {
			return nil, errors.Errorf("pdftotext: the text exceeds %d bytes", maxPlainText)
		}

		return nil, errors.Errorf("pdftotext: %v: %s", err, strings.TrimSpace(stderr.String()))
	}

	text := strings.ToValidUTF8(stdout.String(), "")
	if strings.TrimSpace(strings.ReplaceAll(text, "\f", "")) == "" {
		return nil, ErrNoTextLayer
	}

	var out strings.Builder

	fmt.Fprintf(&out, "# %s\n", title(filename))

	for i, page := range strings.Split(text, "\f") {
		if strings.TrimSpace(page) == "" {
			continue
		}

		fmt.Fprintf(&out, "\n## Page %d\n\n", i+1)
		writeProse(&out, page)
	}

	return io.NopCloser(strings.NewReader(out.String())), nil
}

// title is the base name of a file, without its extension, on one line.
func title(filename string) string {
	name := filepath.Base(filename)
	name = strings.TrimSuffix(name, filepath.Ext(name))

	return strings.Join(strings.Fields(name), " ")
}

// writeProse writes extracted text, escaping a line that Markdown would read
// as a heading.
func writeProse(out *strings.Builder, text string) {
	for line := range strings.SplitSeq(text, "\n") {
		if trimmed := strings.TrimLeft(line, " \t"); strings.HasPrefix(trimmed, "#") {
			line = "\\" + trimmed
		}

		out.WriteString(line)
		out.WriteByte('\n')
	}
}

// boundedBuffer keeps at most max bytes, then fails the writes.
type boundedBuffer struct {
	bytes.Buffer
	max  int
	full bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > b.max {
		b.full = true

		return 0, errors.New("output too large")
	}

	return b.Buffer.Write(p)
}
