package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"io"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/pkg/errors"
)

const (
	// maxPartBytes bounds a part of an office document once unpacked: a small
	// archive may hold gigabytes.
	maxPartBytes = 32 << 20
	// maxNesting bounds the elements inside one another. Real documents stay
	// under a hundred.
	maxNesting = 1000
	// maxCellRunes is the longest cell a table keeps. Past it, the table is
	// there for the layout, and its cells are read as paragraphs.
	maxCellRunes = 500
	// maxColumns is the widest table kept as one. Every row takes the width of
	// the widest: without a bound, a small file makes gigabytes.
	maxColumns = 64
)

// compoundMagic starts the container of the old formats of Office, and of the
// documents with a password of the new ones.
var compoundMagic = []byte("\xd0\xcf\x11\xe0")

var errTooMuchText = unreadable("texte trop long")

// office reads the text of a DOCX or ODT document: its headings, paragraphs,
// lists, tables and notes. It leaves out the headers and footers, the table of
// contents, the comments and the text that tracked changes removed.
func office(ctx context.Context, name string, data []byte) (string, error) {
	// Word wraps a document with a password in the container of the old .doc.
	if bytes.HasPrefix(data, compoundMagic) {
		return "", unreadable("document protégé ou d'un ancien format")
	}
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", unreadable("document illisible")
	}

	w := &officeWriter{ctx: ctx, titles: map[string]int{}}
	if extension(name) == ".odt" {
		err = readODT(archive, w)
	} else {
		err = readDOCX(archive, w)
	}

	if err = documentFault(ctx, err); err != nil {
		return "", err
	}

	text := strings.TrimSpace(w.out.String())
	if text == "" {
		return "", nil
	}

	return title(name) + text + "\n", nil
}

// documentFault turns an error of a reader into what is said of the document:
// everything comes from its bytes.
func documentFault(ctx context.Context, err error) error {
	var fault unreadable
	switch {
	case ctx.Err() != nil:
		return errors.WithStack(ctx.Err())
	case err == nil:
		return nil
	case errors.As(err, &fault):
		return fault
	default:
		return unreadable("document illisible")
	}
}

// part opens a part of the archive, nil when it has none of this name.
func part(archive *zip.Reader, name string) (io.ReadCloser, error) {
	for _, file := range archive.File {
		if file.Name == name {
			reader, err := file.Open()

			return reader, errors.WithStack(err)
		}
	}

	return nil, nil
}

// elements reads the XML of a part, one element after the other, and gives
// each to the functions. A start that returns false skips the whole element.
func elements(ctx context.Context, r io.Reader, start func(xml.StartElement) bool, end func(xml.Name), text func([]byte)) error {
	bounded := &io.LimitedReader{R: r, N: maxPartBytes + 1}
	decoder := xml.NewDecoder(bounded)
	depth, count := 0, 0

	for {
		if count++; count%4096 == 0 && ctx.Err() != nil {
			return errors.WithStack(ctx.Err())
		}

		token, err := decoder.Token()
		if bounded.N <= 0 {
			return errTooMuchText
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return errors.WithStack(err)
		}

		switch token := token.(type) {
		case xml.StartElement:
			if depth++; depth > maxNesting {
				return unreadable("document illisible")
			}
			if !start(token) {
				if err := skip(ctx, decoder, bounded); err != nil {
					return err
				}
				depth--
			}
		case xml.EndElement:
			depth--
			end(token.Name)
		case xml.CharData:
			text(token)
		}
	}
}

// eachElement gives each element of a part to a function. It tells whether the
// archive has the part.
func eachElement(ctx context.Context, archive *zip.Reader, name string, start func(xml.StartElement) bool) (bool, error) {
	reader, err := part(archive, name)
	if err != nil || reader == nil {
		return false, err
	}
	defer reader.Close()

	return true, elements(ctx, reader, start, func(xml.Name) {}, func([]byte) {})
}

// skip reads to the end of the current element. The Skip of the decoder has no
// bound.
func skip(ctx context.Context, decoder *xml.Decoder, bounded *io.LimitedReader) error {
	for depth, count := 1, 1; depth > 0; count++ {
		if count%4096 == 0 && ctx.Err() != nil {
			return errors.WithStack(ctx.Err())
		}

		token, err := decoder.Token()
		if bounded.N <= 0 {
			return errTooMuchText
		}
		if err != nil {
			return errors.WithStack(err)
		}
		switch token.(type) {
		case xml.StartElement:
			if depth++; depth > maxNesting {
				return unreadable("document illisible")
			}
		case xml.EndElement:
			depth--
		}
	}

	return nil
}

func attribute(e xml.StartElement, name string) string {
	for _, a := range e.Attr {
		if a.Name.Local == name {
			return a.Value
		}
	}

	return ""
}

// paragraph is a paragraph being read.
type paragraph struct {
	text strings.Builder
	// level is the one of a heading, 0 for a text, and list the depth in the
	// lists, 0 outside of them.
	level, list int
	ignored     bool
}

// table is a table being read.
type table struct {
	rows [][][]string
	row  [][]string
	cell []string
	// span is how many columns the current cell takes, 0 for one.
	span int
}

// officeWriter turns the paragraphs and tables of a document into Markdown.
type officeWriter struct {
	ctx context.Context
	out strings.Builder
	// titles are the levels of the styles that make headings.
	titles map[string]int
	// open are the paragraphs being read: a text box or a note sits inside
	// another one. What it holds comes after that one.
	open  []*paragraph
	after []*paragraph
	// tables are the tables being read, one inside the other.
	tables []*table
	size   int
	inList bool
}

func (w *officeWriter) current() *paragraph {
	if len(w.open) == 0 {
		return nil
	}

	return w.open[len(w.open)-1]
}

func (w *officeWriter) begin(p *paragraph) { w.open = append(w.open, p) }

func (w *officeWriter) write(text string) {
	if p := w.current(); p != nil {
		p.text.WriteString(text)
		w.size += len(text)
	}
}

// finish ends the current paragraph.
func (w *officeWriter) finish() {
	p := w.current()
	if p == nil {
		return
	}
	w.open = w.open[:len(w.open)-1]
	if len(w.open) > 0 {
		w.after = append(w.after, p)

		return
	}

	w.put(p)
	after := w.after
	w.after = nil
	for _, p := range after {
		w.put(p)
	}
}

func (w *officeWriter) put(p *paragraph) {
	text := strings.Join(strings.FieldsFunc(p.text.String(), unicode.IsSpace), " ")
	if text == "" || p.ignored {
		return
	}
	if len(w.tables) > 0 {
		t := w.tables[len(w.tables)-1]
		t.cell = append(t.cell, text)

		return
	}

	if w.inList && (p.list == 0 || p.level > 0) {
		w.out.WriteString("\n")
	}
	w.inList = false

	switch {
	case p.level > 0:
		// The name of the file is the only heading of the first level.
		w.out.WriteString(strings.Repeat("#", min(p.level+1, 6)) + " " + text + "\n\n")
	case p.list > 0:
		w.out.WriteString(strings.Repeat("  ", min(p.list, 6)-1) + "- " + text + "\n")
		w.inList = true
	default:
		w.out.WriteString(prose(text) + "\n\n")
	}
}

func (w *officeWriter) beginTable() { w.tables = append(w.tables, &table{}) }

func (w *officeWriter) endCell() {
	if len(w.tables) > 0 {
		t := w.tables[len(w.tables)-1]
		t.row, t.cell = append(t.row, t.cell), nil
		// The cells after a wide one stay in their column.
		for ; t.span > 1; t.span-- {
			t.row = append(t.row, nil)
		}
		t.span = 0
	}
}

func (w *officeWriter) endRow() {
	if len(w.tables) == 0 {
		return
	}
	t := w.tables[len(w.tables)-1]
	if slices.ContainsFunc(t.row, func(cell []string) bool { return len(cell) > 0 }) {
		t.rows = append(t.rows, t.row)
	}
	t.row = nil
}

func (w *officeWriter) endTable() {
	if len(w.tables) == 0 {
		return
	}
	t := w.tables[len(w.tables)-1]
	w.tables = w.tables[:len(w.tables)-1]

	// The text of a table inside another one goes to its cell.
	if len(w.tables) > 0 {
		outer := w.tables[len(w.tables)-1]
		for _, row := range t.rows {
			for _, cell := range row {
				outer.cell = append(outer.cell, cell...)
			}
		}

		return
	}

	columns, layout := 0, false
	for _, row := range t.rows {
		columns = max(columns, len(row))
		for _, cell := range row {
			layout = layout || utf8.RuneCountInString(strings.Join(cell, " ")) > maxCellRunes
		}
	}
	if w.inList {
		w.out.WriteString("\n")
		w.inList = false
	}

	if layout || columns < 2 || columns > maxColumns {
		for _, row := range t.rows {
			for _, cell := range row {
				for _, text := range cell {
					w.out.WriteString(prose(text) + "\n\n")
				}
			}
		}

		return
	}

	for i, row := range t.rows {
		w.out.WriteString("|")
		for column := range columns {
			text := ""
			if column < len(row) {
				text = strings.ReplaceAll(strings.Join(row[column], " "), "|", `\|`)
			}
			w.out.WriteString(" " + text + " |")
		}
		w.out.WriteString("\n")
		if i == 0 {
			w.out.WriteString("|" + strings.Repeat(" --- |", columns) + "\n")
		}
	}
	w.out.WriteString("\n")
}

// readDOCX reads a document of Word.
func readDOCX(archive *zip.Reader, w *officeWriter) error {
	document, err := mainPart(w.ctx, archive, "word/document.xml")
	if err != nil {
		return err
	}
	folder := path.Dir(document)
	contents, err := wordStyles(archive, path.Join(folder, "styles.xml"), w)
	if err != nil {
		return err
	}
	for i, name := range []string{document, path.Join(folder, "footnotes.xml"), path.Join(folder, "endnotes.xml")} {
		reader, err := part(archive, name)
		if err != nil {
			return err
		}
		if reader == nil {
			if i == 0 {
				return unreadable("document illisible")
			}
			continue
		}
		err = readWordPart(reader, w, contents)
		_ = reader.Close()
		if err != nil {
			return err
		}
	}

	return nil
}

// mainPart finds the main part of a document of Word or Excel, the usual one
// when the archive does not say.
func mainPart(ctx context.Context, archive *zip.Reader, document string) (string, error) {
	_, err := eachElement(ctx, archive, "_rels/.rels", func(e xml.StartElement) bool {
		if e.Name.Local == "Relationship" && strings.HasSuffix(attribute(e, "Type"), "/officeDocument") {
			document = strings.TrimPrefix(attribute(e, "Target"), "/")
		}

		return true
	})

	return document, err
}

// wordStyles reads the styles that make headings, and returns the ones of the
// table of contents.
func wordStyles(archive *zip.Reader, name string, w *officeWriter) (contents map[string]bool, err error) {
	contents = map[string]bool{}
	reader, err := part(archive, name)
	if err != nil || reader == nil {
		return contents, err
	}
	defer reader.Close()

	id := ""
	parents := map[string]string{}
	err = elements(w.ctx, reader, func(e xml.StartElement) bool {
		value := attribute(e, "val")
		switch e.Name.Local {
		case "style":
			id = attribute(e, "styleId")
		case "basedOn":
			parents[id] = value
		case "name":
			// Word keeps these names in English in every language.
			switch name := strings.ToLower(value); {
			case name == "title":
				w.titles[id] = 1
			case strings.HasPrefix(name, "toc "), name == "table of figures":
				contents[id] = true
			case len(name) == len("heading 1") && strings.HasPrefix(name, "heading "):
				// A level in the style, read after its name, wins.
				if level, err := strconv.Atoi(name[len(name)-1:]); err == nil && level > 0 {
					w.titles[id] = level
				}
			}
		case "outlineLvl":
			w.titles[id] = outline(value)
		}

		return true
	}, func(name xml.Name) {
		if name.Local == "style" {
			id = ""
		}
	}, func([]byte) {})
	if err != nil {
		return nil, err
	}

	// A style takes the level of the one it is based on.
	for id := range parents {
		for parent, steps := parents[id], 0; parent != "" && steps < 20; parent, steps = parents[parent], steps+1 {
			if contents[parent] {
				contents[id] = true
			}
		}
		for parent, steps := parents[id], 0; parent != "" && steps < 20; parent, steps = parents[parent], steps+1 {
			if _, ok := w.titles[id]; ok {
				break
			}
			if level, ok := w.titles[parent]; ok {
				w.titles[id] = level
			}
		}
	}

	return contents, nil
}

// outline turns the level Word gives a paragraph, from 0 to 8 for a heading,
// into the one of the heading, 0 for a text.
func outline(value string) int {
	if level, err := strconv.Atoi(value); err == nil && level >= 0 && level < 9 {
		return level + 1
	}

	return 0
}

func readWordPart(reader io.Reader, w *officeWriter, contents map[string]bool) error {
	// Text counts the elements that hold text, and properties the ones that
	// describe a paragraph.
	text, properties := 0, 0

	err := elements(w.ctx, reader, func(e xml.StartElement) bool {
		if w.size > maxTextBytes {
			return false
		}
		value := attribute(e, "val")

		switch e.Name.Local {
		case "del", "moveFrom", "Fallback", "instrText", "delText":
			// Removed text, and the second version of what Word draws.
			return false
		case "footnote", "endnote":
			// The lines that part the notes from the text.
			return attribute(e, "type") == "" || attribute(e, "type") == "normal"
		case "p":
			w.begin(&paragraph{})
		case "pPr":
			properties++
		case "pPrChange", "rPrChange", "tblPrChange", "trPrChange", "tcPrChange", "sectPrChange":
			return false
		case "t":
			text++
		case "tab", "br", "cr", "ptab":
			if properties == 0 {
				w.write(" ")
			}
		case "noBreakHyphen":
			w.write("-")
		case "tbl":
			w.beginTable()
		}

		if e.Name.Local == "gridSpan" && len(w.tables) > 0 {
			if span, err := strconv.Atoi(value); err == nil && span <= maxColumns {
				w.tables[len(w.tables)-1].span = span
			}
		}

		p := w.current()
		if properties == 0 || p == nil {
			return true
		}
		switch e.Name.Local {
		case "pStyle":
			p.level = w.titles[value]
			p.ignored = contents[value]
		case "outlineLvl":
			p.level = outline(value)
		case "numPr":
			p.list = max(p.list, 1)
		case "ilvl":
			if level, err := strconv.Atoi(value); err == nil && level > 0 && level < 9 {
				p.list = level + 1
			}
		case "numId":
			if value == "0" {
				p.list = 0
			}
		}

		return true
	}, func(name xml.Name) {
		switch name.Local {
		case "p":
			w.finish()
		case "pPr":
			properties--
		case "t":
			text--
		case "tc":
			w.endCell()
		case "tr":
			w.endRow()
		case "tbl":
			w.endTable()
		}
	}, func(data []byte) {
		if text > 0 {
			w.write(string(data))
		}
	})
	if err == nil && w.size > maxTextBytes {
		return errTooMuchText
	}

	return err
}

// refuseLocked refuses a document of LibreOffice with a password.
func refuseLocked(ctx context.Context, archive *zip.Reader) error {
	locked := false
	if _, err := eachElement(ctx, archive, "META-INF/manifest.xml", func(e xml.StartElement) bool {
		locked = locked || e.Name.Local == "encryption-data"

		return true
	}); err != nil {
		return err
	}
	if locked {
		return unreadable("document protégé")
	}

	return nil
}

// readODT reads a text document of LibreOffice.
func readODT(archive *zip.Reader, w *officeWriter) error {
	if err := refuseLocked(w.ctx, archive); err != nil {
		return err
	}

	reader, err := part(archive, "content.xml")
	if err != nil {
		return err
	}
	if reader == nil {
		return unreadable("document illisible")
	}
	defer reader.Close()

	w.titles["Title"] = 1
	lists := 0

	err = elements(w.ctx, reader, func(e xml.StartElement) bool {
		if w.size > maxTextBytes {
			return false
		}

		switch e.Name.Local {
		case "tracked-changes", "annotation", "note-citation", "table-of-content", "illustration-index", "table-index",
			"alphabetical-index", "object-index", "user-index", "bibliography",
			"forms", "script", "scripts", "binary-data", "desc", "title":
			return false
		case "covered-table-cell":
			w.endCell()

			return false
		case "style":
			// The own style of a paragraph names the one it comes from.
			if attribute(e, "parent-style-name") == "Title" {
				w.titles[attribute(e, "name")] = 1
			}
		case "h":
			level, _ := strconv.Atoi(attribute(e, "outline-level"))
			w.begin(&paragraph{level: max(level, 1)})
		case "p":
			w.begin(&paragraph{level: w.titles[attribute(e, "style-name")], list: lists})
		case "s", "tab", "line-break":
			w.write(" ")
		case "list":
			lists++
		case "table":
			w.beginTable()
		}

		return true
	}, func(name xml.Name) {
		switch name.Local {
		case "h", "p":
			w.finish()
		case "list":
			lists--
		case "table-cell":
			w.endCell()
		case "table-row":
			w.endRow()
		case "table":
			w.endTable()
		}
	}, func(data []byte) { w.write(string(data)) })
	if err == nil && w.size > maxTextBytes {
		return errTooMuchText
	}

	return err
}
