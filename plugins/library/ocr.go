package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/beewii/indecis-ocr/ocr"
	"github.com/pkg/errors"
)

const (
	// scanSide is the longest side of a page given to the OCR, in pixels: an
	// A4 page at 200 dots per inch. It bounds the memory whatever the page.
	scanSide = 2339
	// maxScanPages bounds the pages one document has read: each takes seconds.
	maxScanPages = 200
	// maxScanTime bounds the reading of the scanned pages of one document,
	// during which the others wait.
	maxScanTime = 30 * time.Minute
	// maxLate is how many runs try to read every scanned page of a document
	// when the machine is what keeps them from it.
	maxLate = 3
	// maxRenderTime and maxRenderMemory bound the drawing of a page.
	maxRenderTime   = time.Minute
	maxRenderMemory = 256 << 20
)

const (
	// faultScanned is the fault of a scanned PDF without the OCR.
	faultScanned     = unreadable("PDF sans texte, sans doute numérisé")
	faultScanEmpty   = unreadable("PDF numérisé sans texte lisible")
	faultScanTooLong = unreadable("PDF numérisé trop long")
	// faultScanStopped is the fault of a page whose drawing was killed, for
	// want of memory most often.
	faultScanStopped = unreadable("PDF numérisé dont la lecture a été interrompue")
)

// scans reads the pages of a PDF that hold an image rather than a text.
type scans struct {
	// pdftoppm is the path of the command that draws a page.
	pdftoppm string
	// read returns the text of a page.
	read func(*image.Gray) string
}

// openScans loads the OCR, nil when the operator gives none.
func openScans(d deployment) *scans {
	if d.Pdftoppm == "" || d.OCRDir == "" || !isFile(d.Pdftoppm) {
		return nil
	}

	detector, err := ocr.LoadDetector(filepath.Join(d.OCRDir, "det"))
	if err != nil {
		slog.Warn("the OCR does not open: scanned PDFs are left out", slog.Any("error", err))

		return nil
	}
	recognizer, err := ocr.Load(filepath.Join(d.OCRDir, "rec"), ocr.WithInt8(), ocr.WithRetry(0.5))
	if err != nil {
		slog.Warn("the OCR does not open: scanned PDFs are left out", slog.Any("error", err))

		return nil
	}

	return &scans{pdftoppm: d.Pdftoppm, read: func(page *image.Gray) string { return readScan(detector, recognizer, page) }}
}

func isFile(name string) bool {
	info, err := os.Stat(name)

	return err == nil && !info.IsDir()
}

// readScan reads a page, whichever way up it was scanned.
func readScan(detector *ocr.Detector, recognizer *ocr.Recognizer, page *image.Gray) string {
	page, _, boxes, lines := ocr.Orient(detector, recognizer, page)
	straight, angle := ocr.Deskew(page)
	if boxes == nil || angle != 0 {
		boxes, lines = detector.Detect(straight), nil
	}
	if lines == nil {
		lines = recognizer.ReadLines(straight, boxes)
	}
	boxes, lines = ocr.Clean(boxes, lines)

	return strings.Join(ocr.Paragraphs(boxes, lines), "\n\n")
}

// page draws a page of a PDF, from 1, and reads it.
func (s *scans) page(ctx context.Context, file string, number int) (string, error) {
	img, err := s.draw(ctx, file, number)
	if err != nil {
		return "", err
	}

	return s.recognize(img)
}

// recognize reads an image. The OCR met few of the images people scan: a fault
// of its own costs the document, not the plugin.
func (s *scans) recognize(img *image.Gray) (text string, err error) {
	defer func() {
		if fault := recover(); fault != nil {
			slog.Warn("the OCR failed on a page", slog.String("fault", fmt.Sprint(fault)), slog.String("stack", string(debug.Stack())))
			err = unreadable("PDF numérisé que l'OCR ne lit pas")
		}
	}()

	return strings.ToValidUTF8(s.read(img), ""), nil
}

func (s *scans) draw(ctx context.Context, file string, number int) (*image.Gray, error) {
	limit, cancel := context.WithTimeout(ctx, maxRenderTime)
	defer cancel()

	n := strconv.Itoa(number)
	cmd := exec.CommandContext(limit, s.pdftoppm, "-q", "-cropbox", "-gray", "-scale-to", strconv.Itoa(scanSide), "-f", n, "-l", n, "-singlefile", file)
	stdout := &limited{max: scanSide*scanSide + 64}
	cmd.Stdout = stdout
	if err := cmd.Start(); err != nil {
		return nil, errors.Wrap(err, "run pdftoppm")
	}
	// A crafted image may ask for gigabytes, which would count as the memory
	// of the plugin and stop it.
	limitMemory(cmd.Process.Pid, maxRenderMemory)

	err := cmd.Wait()
	switch {
	case ctx.Err() != nil:
		return nil, errors.WithStack(ctx.Err())
	case limit.Err() != nil:
		return nil, faultScanTooLong
	case err != nil && cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == -1:
		return nil, faultScanStopped
	case err != nil:
		return nil, unreadable("PDF illisible ou protégé")
	}

	return readPGM(&stdout.Buffer)
}

// readPGM reads the image pdftoppm writes: a header, then a byte per pixel.
func readPGM(data *bytes.Buffer) (*image.Gray, error) {
	// Line by line: a scan of the numbers would also take the first pixels
	// that look like blanks.
	var header [3]string
	for i := range header {
		line, err := data.ReadString('\n')
		if err != nil {
			return nil, unreadable("PDF illisible ou protégé")
		}
		header[i] = line
	}
	var width, height int
	if _, err := fmt.Sscanf(header[1], "%d %d", &width, &height); err != nil || header[0] != "P5\n" || header[2] != "255\n" ||
		width < 1 || height < 1 || width > scanSide || height > scanSide {
		return nil, unreadable("PDF illisible ou protégé")
	}

	img := image.NewGray(image.Rect(0, 0, width, height))
	if _, err := io.ReadFull(data, img.Pix); err != nil {
		return nil, unreadable("PDF illisible ou protégé")
	}

	return img, nil
}
