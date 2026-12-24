package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bornholm/lightness/sdk/plugin"
)

// scannedPDF makes a PDF whose pages hold a text, or a grey square for an
// empty one.
func scannedPDF(pages ...string) []byte {
	var out bytes.Buffer
	var offsets []int
	object := func(content string) {
		offsets = append(offsets, out.Len())
		fmt.Fprintf(&out, "%d 0 obj\n%s\nendobj\n", len(offsets), content)
	}

	out.WriteString("%PDF-1.4\n")
	object("<</Type/Catalog/Pages 2 0 R>>")
	kids := ""
	for i := range pages {
		kids += fmt.Sprintf("%d 0 R ", 4+2*i)
	}
	object(fmt.Sprintf("<</Type/Pages/Kids[%s]/Count %d>>", kids, len(pages)))
	object("<</Type/Font/Subtype/Type1/BaseFont/Helvetica>>")
	for i, text := range pages {
		drawing := "0.5 g 20 20 100 50 re f"
		if text != "" {
			drawing = "BT /F1 12 Tf 20 50 Td (" + text + ") Tj ET"
		}
		object(fmt.Sprintf("<</Type/Page/Parent 2 0 R/MediaBox[0 0 200 100]/Contents %d 0 R/Resources<</Font<</F1 3 0 R>>>>>>", 5+2*i))
		object(fmt.Sprintf("<</Length %d>>stream\n%s\nendstream", len(drawing), drawing))
	}
	xref := out.Len()
	fmt.Fprintf(&out, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)
	for _, offset := range offsets {
		fmt.Fprintf(&out, "%010d 00000 n \n", offset)
	}
	fmt.Fprintf(&out, "trailer<</Root 1 0 R/Size %d>>\nstartxref\n%d\n%%%%EOF\n", len(offsets)+1, xref)

	return out.Bytes()
}

func poppler(t *testing.T) (pdftotext, pdftoppm string) {
	t.Helper()

	var paths [2]string
	for i, name := range []string{"pdftotext", "pdftoppm"} {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Skip(name + " is not installed")
		}
		paths[i] = path
	}

	return paths[0], paths[1]
}

func TestScannedPages(t *testing.T) {
	pdftotext, pdftoppm := poppler(t)

	var seen []image.Rectangle
	answers := []string{"Devis de toiture", "# Total"}
	alive := 0
	c := converter{pdftotext: pdftotext, alive: func() { alive++ }, scans: &scans{pdftoppm: pdftoppm, read: func(page *image.Gray) string {
		// The square of the page is there, grey on white.
		if page.GrayAt(page.Rect.Dx()/4, page.Rect.Dy()/2).Y > 200 || page.GrayAt(1, 1).Y != 255 {
			t.Error("the page is not the one drawn")
		}
		seen = append(seen, page.Rect)
		if len(seen) > len(answers) {
			panic("a page unlike the others")
		}

		return answers[len(seen)-1]
	}}}

	text, err := c.markdown(t.Context(), "devis.pdf", scannedPDF("", "Avec du texte", "", ""))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# devis\n", "## Page 1\n\nDevis de toiture\n", "## Page 2\n\nAvec du texte", "## Page 3\n\n\\# Total\n"} {
		if !strings.Contains(text, want) {
			t.Errorf("%q is not in %q", want, text)
		}
	}
	if strings.Contains(text, "Page 4") || alive != 3 || len(seen) != 3 || seen[0].Dx() != scanSide {
		t.Errorf("text = %q, alive %d, pages %v", text, alive, seen)
	}

	fault := func(c converter, data []byte) string {
		_, err := c.markdown(t.Context(), "x.pdf", data)
		var fault unreadable
		if !errors.As(err, &fault) {
			t.Errorf("err = %v", err)
		}

		return string(fault)
	}
	if got := fault(c, scannedPDF("")); got != "PDF numérisé que l'OCR ne lit pas" {
		t.Errorf("a fault of the OCR: %q", got)
	}
	c.scans = &scans{pdftoppm: pdftoppm, read: func(*image.Gray) string { return " " }}
	if got := fault(c, scannedPDF("", "")); got != string(faultScanEmpty) {
		t.Errorf("nothing to read: %q", got)
	}
	// Past the limit, the first pages are read, and the others counted.
	var left leftOut
	c.left = &left
	c.scans.read = func(*image.Gray) string { return "lue" }
	if text, err := c.markdown(t.Context(), "x.pdf", scannedPDF(make([]string, maxScanPages+3)...)); err != nil || strings.Count(text, "lue") != maxScanPages || left != (leftOut{pages: 3}) {
		t.Errorf("too many pages: %d read, left %+v, %v", strings.Count(text, "lue"), left, err)
	}

	// The text of the pages is worth more than the scans that do not fit.
	c.scans.read = func(*image.Gray) string { return strings.Repeat("a", maxTextBytes) }
	if text, err := c.markdown(t.Context(), "x.pdf", scannedPDF("", "Avec du texte")); err != nil || !strings.Contains(text, "Avec du texte") || strings.Contains(text, "aaa") || left.pages != 1 {
		t.Errorf("too much text beside a page: %v", err)
	}
	if got := fault(c, scannedPDF("")); got != "texte trop long" {
		t.Errorf("too much text: %q", got)
	}

	ctx, cancel := context.WithCancel(t.Context())
	c.scans.read = func(*image.Gray) string { cancel(); return "x" }
	if _, err := c.markdown(ctx, "x.pdf", scannedPDF("", "")); !errors.Is(err, context.Canceled) {
		t.Errorf("stopped: %v", err)
	}
}

func TestReadPGM(t *testing.T) {
	// The first pixels look like blanks.
	img, err := readPGM(bytes.NewBufferString("P5\n2 2\n255\n\n  \t"))
	if err != nil || !bytes.Equal(img.Pix, []byte("\n  \t")) {
		t.Errorf("%v, %v", img, err)
	}
	for _, bad := range []string{"", "P5\n2 2\n255\nabc", "P5\n9999 2\n255\n", "P5\n-1 2\n255\n", "P6\n1 1\n255\nabc", "P5\n1 1\n65535\nab"} {
		if _, err := readPGM(bytes.NewBufferString(bad)); err == nil {
			t.Errorf("%q was read", bad)
		}
	}
}

// The scanned documents left out before are read once the OCR is there, and
// only once.
func TestScannedDocumentsAreReadLater(t *testing.T) {
	pdftotext, pdftoppm := poppler(t)
	e := newEnv(t)
	e.deploy.Pdftotext = pdftotext
	e.server.files["l1"] = map[string]string{"scan.pdf": string(scannedPDF("")), "vide.pdf": string(scannedPDF("", "")),
		"mixte.pdf": string(scannedPDF("Le chat", "")), "texte.pdf": string(scannedPDF("Le train")), "note.md": "Une note."}
	c := object("c", all("l1"))

	e.sync(c)
	if got := e.server.reports["c"].Message; !strings.Contains(got, string(faultScanned)+" (2)") {
		t.Errorf("without the OCR: %q", got)
	}

	pages := 0
	e.library.scans = &scans{pdftoppm: pdftoppm, read: func(*image.Gray) string {
		switch pages++; pages {
		case 1:
			return "Le jardin est grand."
		case 2:
			return "Le toit en ardoise."
		default:
			return ""
		}
	}}
	e.server.take()
	e.sync(c)
	if opened := e.server.take(); slices.Contains(opened, "note.md") || len(opened) != 4 {
		t.Errorf("read again: %q", opened)
	}
	if got := e.search("jardin", c).Results[0].Path; got != "mixte.pdf" {
		t.Errorf("the scanned page of a PDF with text: %q", got)
	}
	if got := e.search("toit", c).Results[0].Path; got != "scan.pdf" || pages != 4 {
		t.Errorf("with the OCR: %q, %d pages", got, pages)
	}
	if got := e.server.reports["c"]; got.State != plugin.StateWarning || !strings.Contains(got.Message, string(faultScanEmpty)+" (1)") {
		t.Errorf("report = %+v", got)
	}

	e.server.take()
	e.sync(c)
	if opened := e.server.take(); len(opened) != 0 {
		t.Errorf("read again: %q", opened)
	}

	// A page the OCR cannot read is counted, beside the text of the others.
	e.library.scans.read = func(*image.Gray) string { panic("no") }
	e.server.files["l1"] = map[string]string{"autre.pdf": string(scannedPDF("Le jardin", ""))}
	c = object("d", all("l1"))
	e.sync(c)
	if got := e.server.reports["d"]; got.State != plugin.StateWarning || got.Message != "Pages numérisées non lues dans des documents indexés : 1." {
		t.Errorf("report = %+v", got)
	}
}

// A page the machine did not let the plugin read is tried again, a few times.
func TestScannedPagesCutShortAreTriedAgain(t *testing.T) {
	pdftotext, pdftoppm := poppler(t)
	killed := filepath.Join(t.TempDir(), "pdftoppm")
	if err := os.WriteFile(killed, []byte("#!/bin/sh\nkill -9 $$\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	e := newEnv(t)
	e.deploy.Pdftotext = pdftotext
	e.library.scans = &scans{pdftoppm: killed, read: func(*image.Gray) string { return "Le toit" }}
	e.server.files["l1"] = map[string]string{"scan.pdf": string(scannedPDF("")), "mixte.pdf": string(scannedPDF("Le chat", ""))}
	c := object("c", all("l1"))

	for run := range maxLate + 1 {
		e.server.take()
		e.sync(c)
		want := 2
		if run == maxLate {
			want = 0
		}
		if opened := e.server.take(); len(opened) != want {
			t.Errorf("run %d read %q", run, opened)
		}
		if got := e.search("chat", c).Results; len(got) != 1 || got[0].Path != "mixte.pdf" {
			t.Errorf("run %d: %+v", run, got)
		}
	}
	if got := e.server.reports["c"].Message; !strings.Contains(got, string(faultScanStopped)+" (1)") || !strings.Contains(got, "indexés : 1.") {
		t.Errorf("report = %q", got)
	}

	// One more document, that the second run reads in full. The third one has
	// nothing left to do.
	e.server.files["l1"]["autre.pdf"] = string(scannedPDF("Le train", ""))
	e.sync(c)
	e.library.scans.pdftoppm = pdftoppm
	e.sync(c)
	if got := e.search("toit", c).Results; len(got) == 0 || got[0].Path != "autre.pdf" {
		t.Errorf("read in full: %+v", got)
	}
	e.server.take()
	e.sync(c)
	if opened := e.server.take(); len(opened) != 0 {
		t.Errorf("read again: %q", opened)
	}
}

// LIGHTNESS_TEST_OCR_DIR names the directory of the models of indecis-ocr, and
// LIGHTNESS_TEST_OCR_PDF a scanned PDF.
func TestRealOCR(t *testing.T) {
	dir, file := os.Getenv("LIGHTNESS_TEST_OCR_DIR"), os.Getenv("LIGHTNESS_TEST_OCR_PDF")
	if dir == "" || file == "" {
		t.Skip("no models")
	}
	pdftotext, pdftoppm := poppler(t)
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}

	c := newLibrary("").reader(deployment{Pdftotext: pdftotext, Pdftoppm: pdftoppm, OCRDir: dir})
	text, err := c.markdown(t.Context(), "scan.pdf", data)
	if err != nil || len(strings.Fields(text)) < 100 {
		t.Errorf("%d words, %v", len(strings.Fields(text)), err)
	}
	t.Log(len(strings.Fields(text)), "words")
}
