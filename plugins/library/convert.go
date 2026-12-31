package main

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bornholm/amoxtli/convert/native"
	"github.com/pkg/errors"
	"golang.org/x/text/encoding/charmap"
)

const (
	// maxFileBytes bounds a file, and maxTextBytes the text it holds: about
	// 600,000 words, an hour of work for the engine.
	maxFileBytes = 64 << 20
	maxTextBytes = 4 << 20
	// maxPDFTime bounds the reading of the text layer of one PDF.
	maxPDFTime = 2 * time.Minute
)

// unreadable is why a document cannot be indexed. It says so to an
// administrator, and lasts until the file changes.
type unreadable string

func (u unreadable) Error() string { return string(u) }

// converter turns the files it knows into Markdown.
type converter struct {
	// pdftotext is the path of the command, empty without it.
	pdftotext string
	// scans reads the pages without text, nil without the OCR.
	scans *scans
	// alive is called before each page the OCR reads, when set.
	alive func()
	// left receives what the OCR left out, when set.
	left *leftOut
}

func extension(name string) string { return strings.ToLower(path.Ext(name)) }

// supports tells whether files of this name can be read.
func (c converter) supports(name string) bool {
	switch extension(name) {
	case ".md", ".markdown", ".docx", ".docm", ".odt":
		return true
	case ".pdf":
		return c.pdftotext != ""
	default:
		return readByAmoxtli(name)
	}
}

// readByAmoxtli tells whether amoxtli reads the files of this name.
func readByAmoxtli(name string) bool {
	switch extension(name) {
	case ".txt", ".doc", ".xlsx", ".xlsm", ".ods", ".xls":
		return true
	default:
		return false
	}
}

func (c converter) markdown(ctx context.Context, name string, data []byte) (string, error) {
	var (
		text string
		err  error
	)

	switch ext := extension(name); {
	case ext == ".md" || ext == ".markdown":
		text, err = decode(data)
	case ext == ".pdf":
		text, err = c.pdf(ctx, name, data)
	case ext == ".docx" || ext == ".docm" || ext == ".odt",
		// Some programs give the name .doc to anything.
		ext == ".doc" && bytes.HasPrefix(data, []byte("PK\x03\x04")):
		text, err = office(ctx, name, data)
	case readByAmoxtli(name):
		text, err = c.amoxtli(ctx, name, data)
	default:
		err = unreadable("format non lu")
	}

	switch {
	case err != nil:
		return "", err
	case strings.TrimSpace(text) == "":
		return "", unreadable("document vide")
	case len(text) > maxTextBytes:
		return "", unreadable("texte trop long")
	}

	return text, nil
}

// truncated is what amoxtli writes before a spreadsheet it read in part.
const truncated = "---\ntruncated: true\n---\n\n"

// amoxtli reads a text, an old document of Word or a spreadsheet.
func (c converter) amoxtli(ctx context.Context, name string, data []byte) (string, error) {
	reader, err := native.NewConverter().Convert(ctx, name, bytes.NewReader(data))
	if errors.Is(err, native.ErrUnreadable) {
		return "", inFrench(err)
	}
	// A document never stops the ones after it.
	if err != nil {
		return "", documentFault(ctx, err)
	}
	defer reader.Close()

	content, err := io.ReadAll(reader)
	if err != nil {
		return "", errors.WithStack(err)
	}

	text, short := strings.CutPrefix(string(content), truncated)
	if c.left != nil {
		c.left.short = short
	}
	if short {
		text += "\n\nUne partie de ce tableur n'est pas dans l'index.\n"
	}
	// The spreadsheets have the title already.
	if ext := extension(name); ext == ".txt" || ext == ".doc" {
		text = title(name) + lowered(text)
	}

	return text, nil
}

// lowered puts the headings one level down, below the title: an excerpt then
// says which document it comes from.
func lowered(text string) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if strings.HasPrefix(line, "#") && !strings.HasPrefix(line, "######") {
			lines[i] = "#" + line
		}
	}

	return strings.Join(lines, "\n")
}

// inFrench says to an administrator why amoxtli did not read a document.
func inFrench(err error) unreadable {
	switch strings.TrimPrefix(err.Error(), native.ErrUnreadable.Error()+": ") {
	case "protected by a password":
		return "document protégé"
	case "format too old":
		return "document d'un format trop ancien"
	case "not a Word 97-2003 document":
		return "ce n'est pas un document Word"
	case "not a text":
		return "ce n'est pas un texte"
	case "unknown encoding":
		return "encodage non lu"
	case "no text":
		return "document vide"
	case "text too long":
		return errTooMuchText
	default:
		return "document illisible"
	}
}

// decode reads a text in UTF-8, or in the encoding old Windows files have.
func decode(data []byte) (string, error) {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if bytes.IndexByte(data, 0) >= 0 {
		return "", unreadable("ce n'est pas un texte")
	}
	if !utf8.Valid(data) {
		decoded, err := charmap.Windows1252.NewDecoder().Bytes(data)
		if err != nil {
			return "", unreadable("encodage non lu")
		}
		data = decoded
	}

	return strings.ReplaceAll(string(data), "\r\n", "\n"), nil
}

// formats says which extensions the plugin did not read, the most frequent
// first.
func formats(count map[string]int) string {
	const shown = 8

	order := slices.SortedFunc(maps.Keys(count), func(a, b string) int {
		return cmp.Or(cmp.Compare(count[b], count[a]), cmp.Compare(a, b))
	})

	var parts []string
	rest := 0
	for _, ext := range order {
		if ext == "" || len(ext) > 10 || len(parts) == shown {
			rest += count[ext]
			continue
		}
		parts = append(parts, fmt.Sprintf("%s (%d)", ext, count[ext]))
	}
	if rest > 0 {
		parts = append(parts, fmt.Sprintf("autres (%d)", rest))
	}

	return strings.Join(parts, ", ")
}

func title(name string) string {
	base := path.Base(name)

	return "# " + strings.Join(strings.Fields(strings.TrimSuffix(base, path.Ext(base))), " ") + "\n\n"
}

// prose keeps a line of plain text from being read as a heading.
func prose(text string) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if trimmed := strings.TrimLeft(line, " "); strings.HasPrefix(trimmed, "#") {
			lines[i] = "\\" + trimmed
		}
	}

	return strings.Join(lines, "\n")
}

// pdf reads the text layer of a PDF, one section for each page.
func (c converter) pdf(ctx context.Context, name string, data []byte) (string, error) {
	file, err := os.CreateTemp("", "library-*.pdf")
	if err != nil {
		return "", errors.WithStack(err)
	}
	defer os.Remove(file.Name())

	_, err = file.Write(data)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", errors.WithStack(err)
	}

	stdout := &limited{max: maxTextBytes}
	limit, cancel := context.WithTimeout(ctx, maxPDFTime)
	defer cancel()
	cmd := exec.CommandContext(limit, c.pdftotext, "-enc", "UTF-8", "-q", file.Name(), "-")
	cmd.Stdout = stdout

	err = cmd.Run()
	switch {
	case ctx.Err() != nil:
		return "", errors.WithStack(ctx.Err())
	case limit.Err() != nil:
		return "", unreadable("PDF trop long à lire")
	case stdout.full:
		return "", unreadable("texte trop long")
	case err != nil:
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return "", unreadable("PDF illisible ou protégé")
		}

		return "", errors.Wrap(err, "run pdftotext")
	}

	text := strings.ToValidUTF8(stdout.String(), "")
	// A form feed ends each page.
	pages := strings.Split(strings.TrimSuffix(text, "\f"), "\f")
	if pages, err = c.scanned(ctx, file.Name(), pages); err != nil {
		return "", err
	}

	var out strings.Builder
	out.WriteString(title(name))
	for i, page := range pages {
		if strings.TrimSpace(page) != "" {
			out.WriteString("## Page " + itoa(i+1) + "\n\n" + prose(page) + "\n")
		}
	}

	return out.String(), nil
}

// leftOut is what was not read of a document: the pages are the ones the OCR
// left.
type leftOut struct {
	pages int
	// short tells that the end of a spreadsheet was left out.
	short bool
	// late tells that a slow or loaded machine may be why: another run may
	// read more.
	late bool
}

// scanned reads with the OCR the pages of a PDF that have no text. The ones it
// could not read are left out and counted: the others are worth having.
func (c converter) scanned(ctx context.Context, file string, pages []string) ([]string, error) {
	blank := func(page string) bool { return strings.TrimSpace(page) == "" }
	var missing []int
	// The headings of the pages take some room too.
	size := 64 << 10
	for i, page := range pages {
		size += len(page)
		if blank(page) {
			missing = append(missing, i)
		}
	}

	switch {
	case len(missing) == 0:
		return pages, nil
	case c.scans == nil && len(missing) == len(pages):
		return nil, faultScanned
	case c.scans == nil:
		return pages, nil
	}

	var first unreadable
	left := leftOut{pages: max(len(missing)-maxScanPages, 0)}
	missing = missing[:len(missing)-left.pages]
	if c.left != nil {
		defer func() { *c.left = left }()
	}
	start := time.Now()

	for done, i := range missing {
		if time.Since(start) > maxScanTime {
			first = cmp.Or(first, faultScanTooLong)
			left.pages += len(missing) - done
			left.late = true
			break
		}
		if c.alive != nil {
			c.alive()
		}

		text, err := c.scans.page(ctx, file, i+1)
		var fault unreadable
		if errors.As(err, &fault) {
			first = cmp.Or(first, fault)
			left.pages++
			left.late = left.late || fault == faultScanTooLong || fault == faultScanStopped
			continue
		}
		if err != nil {
			return nil, err
		}
		if size+len(text) > maxTextBytes {
			first = cmp.Or(first, "texte trop long")
			left.pages += len(missing) - done
			break
		}
		size += len(text)
		pages[i] = text
	}
	if !slices.ContainsFunc(pages, func(page string) bool { return !blank(page) }) {
		return nil, cmp.Or(first, faultScanEmpty)
	}
	return pages, nil
}

// limited keeps what a command writes up to a size, then stops it.
type limited struct {
	bytes.Buffer
	max  int
	full bool
}

func (l *limited) Write(p []byte) (int, error) {
	if l.Len()+len(p) > l.max {
		l.full = true

		return 0, errors.New("too much text")
	}

	return l.Buffer.Write(p)
}
