package main

import (
	"bytes"
	"strconv"
	"strings"
	"unicode"

	"codeberg.org/go-pdf/fpdf"
	"github.com/pkg/errors"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/gobolditalic"
	"golang.org/x/image/font/gofont/goitalic"
	"golang.org/x/image/font/gofont/gomono"
	"golang.org/x/image/font/gofont/gomonobold"
	"golang.org/x/image/font/gofont/goregular"
)

// The Go fonts are embedded in the binary: the plugin reads no file, and
// their Unicode coverage holds French and the other Latin, Greek and
// Cyrillic scripts.
const (
	sansFont = "go"
	monoFont = "gomono"
)

// PageSizes are the page formats the tool accepts.
var PageSizes = []string{"A4", "A5", "A3", "Letter", "Legal"}

const (
	margin      = 20.0 // mm
	bodySize    = 11.0 // pt
	codeSize    = 9.0  // pt
	lineFactor  = 1.45 // line height as a multiple of the font size
	listIndent  = 6.0  // mm per list level
	quoteIndent = 6.0  // mm
)

var headingSizes = []float64{20, 16, 14, 12.5, 11.5, 11}

// Render turns Markdown into a PDF and returns the document and its number of
// pages.
func Render(markdown, title, pageSize string) ([]byte, int, error) {
	if pageSize == "" {
		pageSize = "A4"
	}

	pdf := fpdf.NewCustom(&fpdf.InitType{OrientationStr: "P", UnitStr: "mm", SizeStr: pageSize})
	pdf.AddUTF8FontFromBytes(sansFont, "", goregular.TTF)
	pdf.AddUTF8FontFromBytes(sansFont, "B", gobold.TTF)
	pdf.AddUTF8FontFromBytes(sansFont, "I", goitalic.TTF)
	pdf.AddUTF8FontFromBytes(sansFont, "BI", gobolditalic.TTF)
	pdf.AddUTF8FontFromBytes(monoFont, "", gomono.TTF)
	pdf.AddUTF8FontFromBytes(monoFont, "B", gomonobold.TTF)
	pdf.SetMargins(margin, margin, margin)
	pdf.SetAutoPageBreak(true, margin)
	pdf.SetCreator("lightness documents.render_pdf", true)
	if title != "" {
		pdf.SetTitle(title, true)
	}
	pdf.AliasNbPages("{nb}")
	pdf.SetFooterFunc(func() {
		pdf.SetY(-margin + 5)
		pdf.SetFont(sansFont, "", 8)
		pdf.SetTextColor(120, 120, 120)
		pdf.CellFormat(0, 5, strconv.Itoa(pdf.PageNo())+" / {nb}", "", 0, "C", false, 0, "")
	})
	pdf.AddPage()

	r := &renderer{pdf: pdf, left: margin}

	if title != "" {
		r.setFont(style{bold: true}, 22)
		pdf.MultiCell(0, 22*lineFactor*ptToMM, title, "", "L", false)
		pdf.Ln(4)
	}

	md := goldmark.New(goldmark.WithExtensions(extension.Table, extension.Strikethrough))
	source := []byte(markdown)
	doc := md.Parser().Parse(text.NewReader(source))

	r.source = source
	r.blocks(doc, 0)

	if err := pdf.Error(); err != nil {
		return nil, 0, errors.Wrap(err, "render")
	}

	pages := pdf.PageNo()

	var buf bytes.Buffer
	if err := pdf.Output(&buf); err != nil {
		return nil, 0, errors.Wrap(err, "write the PDF")
	}

	return buf.Bytes(), pages, nil
}

const ptToMM = 25.4 / 72

type style struct {
	bold, italic, mono, strike, link bool
}

type renderer struct {
	pdf    *fpdf.Fpdf
	source []byte
	// left is the left margin of the current block, moved by lists and
	// quotes.
	left float64
	size float64
	gray bool
}

func (r *renderer) setFont(s style, size float64) {
	family, flags := sansFont, ""
	if s.mono {
		family = monoFont
		if s.bold {
			flags += "B"
		}
	} else {
		if s.bold {
			flags += "B"
		}
		if s.italic {
			flags += "I"
		}
	}
	if s.link {
		flags += "U"
	}
	if s.strike {
		flags += "S"
	}

	r.pdf.SetFont(family, flags, size)
	r.size = size

	switch {
	case s.link:
		r.pdf.SetTextColor(30, 80, 170)
	case r.gray:
		r.pdf.SetTextColor(90, 90, 90)
	default:
		r.pdf.SetTextColor(20, 20, 20)
	}
}

func (r *renderer) lineHeight(size float64) float64 {
	return size * lineFactor * ptToMM
}

func (r *renderer) setLeft(left float64) {
	r.left = left
	r.pdf.SetLeftMargin(left)
	r.pdf.SetX(left)
}

// blocks renders the block children of n.
func (r *renderer) blocks(n ast.Node, depth int) {
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		r.block(c, depth)
	}
}

func (r *renderer) block(n ast.Node, depth int) {
	pdf := r.pdf

	switch n := n.(type) {
	case *ast.Heading:
		size := headingSizes[min(n.Level, len(headingSizes))-1]
		pdf.Ln(size * 0.35)
		r.inlines(n, style{bold: true}, size)
		pdf.Ln(r.lineHeight(size))
		pdf.Ln(1.5)

	case *ast.Paragraph, *ast.TextBlock:
		r.inlines(n, style{}, bodySize)
		pdf.Ln(r.lineHeight(bodySize))
		if _, ok := n.(*ast.Paragraph); ok {
			pdf.Ln(2)
		}

	case *ast.List:
		r.list(n, depth)
		if depth == 0 {
			pdf.Ln(2)
		}

	case *ast.FencedCodeBlock, *ast.CodeBlock:
		r.code(n)

	case *ast.Blockquote:
		left := r.left
		r.setLeft(left + quoteIndent)
		y := pdf.GetY()
		gray := r.gray
		r.gray = true
		r.blocks(n, depth)
		r.gray = gray
		if pdf.GetY() > y {
			pdf.SetDrawColor(190, 190, 190)
			pdf.SetLineWidth(0.8)
			pdf.Line(left+1.5, y, left+1.5, pdf.GetY()-2)
		}
		r.setLeft(left)

	case *ast.ThematicBreak:
		pdf.Ln(2)
		w, _ := pdf.GetPageSize()
		pdf.SetDrawColor(200, 200, 200)
		pdf.SetLineWidth(0.3)
		pdf.Line(r.left, pdf.GetY(), w-margin, pdf.GetY())
		pdf.Ln(4)

	case *extast.Table:
		r.table(n)
		pdf.Ln(3)

	case *ast.HTMLBlock:
		var b strings.Builder
		for i := 0; i < n.Lines().Len(); i++ {
			seg := n.Lines().At(i)
			b.Write(seg.Value(r.source))
		}
		r.setFont(style{mono: true}, codeSize)
		pdf.MultiCell(0, r.lineHeight(codeSize), strings.TrimRight(b.String(), "\n"), "", "L", false)
		pdf.Ln(2)

	default:
		r.blocks(n, depth)
	}
}

func (r *renderer) list(n *ast.List, depth int) {
	pdf := r.pdf
	left := r.left
	number := n.Start
	if number == 0 {
		number = 1
	}

	for item := n.FirstChild(); item != nil; item = item.NextSibling() {
		marker := "•"
		if n.IsOrdered() {
			marker = strconv.Itoa(number) + "."
			number++
		}

		r.setFont(style{}, bodySize)
		indent := left + listIndent*0.5
		pdf.SetX(indent)
		pdf.CellFormat(listIndent, r.lineHeight(bodySize), marker, "", 0, "L", false, 0, "")
		r.setLeft(indent + listIndent)
		pdf.SetX(indent + listIndent)

		r.blocks(item, depth+1)
		r.setLeft(left)

		if !n.IsTight {
			pdf.Ln(1.5)
		}
	}
}

func (r *renderer) code(n ast.Node) {
	pdf := r.pdf

	var b strings.Builder
	for i := 0; i < n.Lines().Len(); i++ {
		seg := n.Lines().At(i)
		b.Write(seg.Value(r.source))
	}
	code := strings.TrimRight(strings.ReplaceAll(b.String(), "\t", "    "), "\n")

	r.setFont(style{mono: true}, codeSize)
	pdf.SetFillColor(244, 244, 244)
	pdf.Ln(1)
	pdf.MultiCell(0, r.lineHeight(codeSize), code, "", "L", true)
	pdf.Ln(3)
}

// inlines writes the inline children of n as one flowing paragraph.
func (r *renderer) inlines(n ast.Node, s style, size float64) {
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		r.inline(c, s, size)
	}
}

func (r *renderer) inline(n ast.Node, s style, size float64) {
	pdf := r.pdf
	lh := r.lineHeight(size)

	switch n := n.(type) {
	case *ast.Text:
		r.setFont(s, size)
		pdf.Write(lh, string(n.Segment.Value(r.source)))
		switch {
		case n.HardLineBreak():
			pdf.Ln(lh)
		case n.SoftLineBreak():
			pdf.Write(lh, " ")
		}

	case *ast.String:
		r.setFont(s, size)
		pdf.Write(lh, string(n.Value))

	case *ast.Emphasis:
		inner := s
		if n.Level >= 2 {
			inner.bold = true
		} else {
			inner.italic = true
		}
		r.inlines(n, inner, size)

	case *extast.Strikethrough:
		inner := s
		inner.strike = true
		r.inlines(n, inner, size)

	case *ast.CodeSpan:
		inner := s
		inner.mono = true
		r.setFont(inner, size*0.92)
		pdf.Write(lh, plainText(n, r.source))

	case *ast.Link:
		inner := s
		inner.link = true
		r.setFont(inner, size)
		pdf.WriteLinkString(lh, plainText(n, r.source), string(n.Destination))

	case *ast.AutoLink:
		inner := s
		inner.link = true
		r.setFont(inner, size)
		url := string(n.URL(r.source))
		pdf.WriteLinkString(lh, url, url)

	case *ast.Image:
		inner := s
		inner.italic = true
		r.setFont(inner, size)
		pdf.Write(lh, "["+plainText(n, r.source)+"]")

	case *ast.RawHTML:
		r.setFont(s, size)
		for i := 0; i < n.Segments.Len(); i++ {
			seg := n.Segments.At(i)
			pdf.Write(lh, string(seg.Value(r.source)))
		}

	default:
		r.inlines(n, s, size)
	}
}

// plainText returns the text of the inline children of n, without styles.
func plainText(n ast.Node, source []byte) string {
	var b strings.Builder

	_ = ast.Walk(n, func(c ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}

		switch c := c.(type) {
		case *ast.Text:
			b.Write(c.Segment.Value(source))
			if c.SoftLineBreak() || c.HardLineBreak() {
				b.WriteByte(' ')
			}
		case *ast.String:
			b.Write(c.Value)
		case *ast.AutoLink:
			b.Write(c.URL(source))
		}

		return ast.WalkContinue, nil
	})

	return b.String()
}

// table renders a table with columns sized to their content, wrapping the
// text of the cells. Cells are rendered as plain text, the header in bold.
func (r *renderer) table(n *extast.Table) {
	pdf := r.pdf

	var rows [][]string
	var header int
	for row := n.FirstChild(); row != nil; row = row.NextSibling() {
		var cells []string
		for cell := row.FirstChild(); cell != nil; cell = cell.NextSibling() {
			cells = append(cells, strings.TrimSpace(plainText(cell, r.source)))
		}
		if _, ok := row.(*extast.TableHeader); ok {
			header++
		}
		rows = append(rows, cells)
	}

	cols := 0
	for _, row := range rows {
		cols = max(cols, len(row))
	}
	if cols == 0 {
		return
	}

	pageW, pageH := pdf.GetPageSize()
	avail := pageW - margin - r.left
	size := bodySize - 1
	lh := r.lineHeight(size)
	pad := 1.5

	// Each column gets its share of the width in proportion to its widest
	// cell, with a floor so that no column collapses.
	r.setFont(style{bold: true}, size)
	natural := make([]float64, cols)
	for _, row := range rows {
		for i, cell := range row {
			natural[i] = max(natural[i], pdf.GetStringWidth(cell)+2*pad)
		}
	}
	total := 0.0
	for _, w := range natural {
		total += w
	}
	widths := make([]float64, cols)
	for i, w := range natural {
		if total <= avail {
			widths[i] = w + (avail-total)/float64(cols)
		} else {
			widths[i] = max(avail/float64(cols)*0.5, avail*w/total)
		}
	}
	sum := 0.0
	for _, w := range widths {
		sum += w
	}
	for i := range widths {
		widths[i] *= avail / sum
	}

	pdf.SetDrawColor(190, 190, 190)
	pdf.SetLineWidth(0.2)

	for ri, row := range rows {
		isHeader := ri < header
		s := style{bold: isHeader}
		r.setFont(s, size)

		lines := make([][]string, cols)
		height := 0.0
		for i := 0; i < cols; i++ {
			cell := ""
			if i < len(row) {
				cell = row[i]
			}
			lines[i] = splitLines(pdf, cell, widths[i]-2*pad)
			height = max(height, float64(len(lines[i]))*lh+2*pad)
		}

		if pdf.GetY()+height > pageH-margin {
			pdf.AddPage()
		}

		x, y := r.left, pdf.GetY()
		for i := 0; i < cols; i++ {
			if isHeader {
				pdf.SetFillColor(235, 235, 235)
				pdf.Rect(x, y, widths[i], height, "FD")
			} else {
				pdf.Rect(x, y, widths[i], height, "D")
			}
			for li, line := range lines[i] {
				pdf.SetXY(x+pad, y+pad+float64(li)*lh)
				pdf.CellFormat(widths[i]-2*pad, lh, line, "", 0, "L", false, 0, "")
			}
			x += widths[i]
		}
		pdf.SetXY(r.left, y+height)
	}
}

// splitLines wraps text to a width, breaking words longer than the width.
func splitLines(pdf *fpdf.Fpdf, s string, width float64) []string {
	if s == "" {
		return []string{""}
	}

	var lines []string
	var line string
	for _, word := range strings.FieldsFunc(s, unicode.IsSpace) {
		candidate := word
		if line != "" {
			candidate = line + " " + word
		}
		if pdf.GetStringWidth(candidate) <= width {
			line = candidate
			continue
		}
		if line != "" {
			lines = append(lines, line)
		}
		line = ""
		for _, r := range word {
			if line != "" && pdf.GetStringWidth(line+string(r)) > width {
				lines = append(lines, line)
				line = ""
			}
			line += string(r)
		}
	}
	if line != "" || len(lines) == 0 {
		lines = append(lines, line)
	}

	return lines
}
