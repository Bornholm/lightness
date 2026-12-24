package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/pkg/errors"
)

// deployment is what the operator sets in the descriptor.
type deployment struct {
	// ModelDir is the directory of the embeddings model. Without it, or
	// when it does not exist or is empty, the search is by words only.
	ModelDir string `json:"model_dir"`
	// Pdftotext is the path of the command. Without it, no PDF is read.
	Pdftotext string `json:"pdftotext"`
	// Pdftoppm is the path of the command, and OCRDir the directory of the
	// models of indecis-ocr, det and rec. Without both, a scanned PDF is left
	// out.
	Pdftoppm string `json:"pdftoppm"`
	OCRDir   string `json:"ocr_dir"`
	// Threads bounds the processors the model takes, 2 at most by default.
	Threads int `json:"threads"`
}

func (d deployment) converter() converter {
	if !isFile(d.Pdftotext) {
		return converter{}
	}

	return converter{pdftotext: d.Pdftotext}
}

func readDeployment(raw json.RawMessage) (deployment, error) {
	var d deployment
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &d); err != nil {
			return d, errors.Wrap(err, "settings of the descriptor")
		}
	}
	if d.Threads <= 0 {
		d.Threads = min(runtime.NumCPU(), 2)
	}

	return d, nil
}

// indexFormat changes when an index made before cannot serve: it is then made
// again.
const indexFormat = "1"

// library opens its index with the first job or call, and keeps it open.
type library struct {
	dir string
	// model opens the model, for the tests to stand in for it.
	model func(dir string, threads int) (embedder, error)

	mu   sync.Mutex
	open *index

	scans *scans
}

// reader returns the converter of a job, with the OCR. A job
// tries again to open the OCR when the one before it could not.
func (l *library) reader(d deployment) converter {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.scans == nil {
		l.scans = openScans(d)
	}
	c := d.converter()
	c.scans = l.scans

	return c
}

// index is everything the plugin keeps, open.
type index struct {
	engine  *engine
	catalog *catalog
	cache   *vectorCache
	// byWords is set when there is no model.
	byWords bool
}

func newLibrary(dir string) *library { return &library{dir: dir, model: openModel} }

func (l *library) index(ctx context.Context, d deployment) (*index, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.open != nil {
		return l.open, nil
	}
	if l.dir == "" {
		return nil, errors.New("this plugin needs data_dir in its descriptor")
	}

	// What is opened lives longer than the call that opens it.
	opened, err := l.openIndex(context.WithoutCancel(ctx), d)
	if err != nil {
		return nil, err
	}
	l.open = opened

	return opened, nil
}

func (l *library) openIndex(ctx context.Context, d deployment) (_ *index, err error) {
	var vectors *embeddings
	x := &index{byWords: true}
	defer func() {
		if err != nil {
			_ = x.close()
		}
	}()

	space := "words"
	missing := d.ModelDir != "" && noModel(d.ModelDir)
	if missing {
		slog.Warn("no model in model_dir: the search is by words only", slog.String("model_dir", d.ModelDir))
		d.ModelDir = ""
	}
	if d.ModelDir != "" {
		if space, err = fingerprint(d.ModelDir); err != nil {
			return nil, errors.Wrap(err, "read the model")
		}
		model, err := l.model(d.ModelDir, d.Threads)
		if err != nil {
			return nil, errors.Wrap(err, "open the model")
		}
		if x.cache, err = openVectorCache(filepath.Join(l.dir, "vectors.db"), space); err != nil {
			return nil, err
		}
		vectors = &embeddings{model: model, cache: x.cache}
		x.byWords = false
	}

	// Two models never share an index: another one starts a new directory.
	name := "index-" + indexFormat + "-" + space
	// The index of a model that is missing serves again once it is back.
	if !missing {
		if err := l.removeOthers(name); err != nil {
			return nil, err
		}
	}
	dir := filepath.Join(l.dir, name)

	if err = x.openAt(ctx, dir, vectors); err == nil {
		return x, nil
	}

	// An index that does not open is made again, from the files and the
	// vectors kept.
	warn("the index does not open: it is made again", err)
	if err := os.RemoveAll(dir); err != nil {
		return nil, errors.WithStack(err)
	}
	err = x.openAt(ctx, dir, vectors)

	return x, err
}

func (x *index) openAt(ctx context.Context, dir string, vectors *embeddings) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return errors.WithStack(err)
	}

	engine, err := openEngine(ctx, dir, vectors)
	if err != nil {
		return err
	}
	catalog, err := openCatalog(filepath.Join(dir, "catalog.db"))
	if err != nil {
		_ = engine.close()

		return err
	}
	x.engine, x.catalog = engine, catalog

	return nil
}

func (l *library) removeOthers(name string) error {
	entries, err := os.ReadDir(l.dir)
	if err != nil {
		return errors.WithStack(err)
	}

	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "index-") && entry.Name() != name {
			if err := os.RemoveAll(filepath.Join(l.dir, entry.Name())); err != nil {
				return errors.WithStack(err)
			}
		}
	}

	return nil
}

func (x *index) close() error {
	var first error
	keep := func(err error) {
		if first == nil {
			first = err
		}
	}
	if x.engine != nil {
		keep(x.engine.close())
	}
	if x.catalog != nil {
		keep(x.catalog.close())
	}
	if x.cache != nil {
		keep(x.cache.close())
	}

	return first
}

func (l *library) close() error {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.open == nil {
		return nil
	}
	err := l.open.close()
	l.open = nil

	return err
}

// noModel tells whether the directory of the model does not exist or is empty:
// the descriptor names where a model goes, and none is there yet. A model that
// is there and cannot be read is a mistake to report.
func noModel(dir string) bool {
	entries, err := os.ReadDir(dir)

	return errors.Is(err, os.ErrNotExist) || err == nil && len(entries) == 0
}

// fingerprint names a model by the content of its files.
func fingerprint(dir string) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", errors.WithStack(err)
	}

	hash := sha256.New()
	for _, entry := range entries {
		file, err := os.Open(filepath.Join(dir, entry.Name()))
		if err != nil {
			return "", errors.WithStack(err)
		}
		if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
			_ = file.Close()
			continue
		}
		_, _ = io.WriteString(hash, entry.Name()+"\x00")
		_, err = io.Copy(hash, file)
		_ = file.Close()
		if err != nil {
			return "", errors.WithStack(err)
		}
	}

	return hex.EncodeToString(hash.Sum(nil)[:8]), nil
}
