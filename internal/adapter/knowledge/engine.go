// Package knowledge adapts Amoxtli (github.com/bornholm/amoxtli) to the
// knowledge bases of lightness: one engine collection per base, one indexed
// document per file version, addressed by a source URL the caller chooses.
//
// The engine searches in full text only. The vector index of Amoxtli v0.20.0
// does not build against the SQLite driver lightness uses (see PLAN.md, phase
// 11), so this package never imports it.
package knowledge

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/bornholm/amoxtli"
	"github.com/bornholm/amoxtli/convert"
	bleveIndex "github.com/bornholm/amoxtli/index/bleve"
	gormStore "github.com/bornholm/amoxtli/ingest/gorm"
	"github.com/bornholm/amoxtli/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

var _ port.KnowledgeEngine = &Engine{}

// The errors of the engine are those of the port.
var (
	ErrInvalidCursor = port.ErrKnowledgeCursor
	ErrUnsupported   = port.ErrKnowledgeUnsupported
)

// excerptRunes bounds the excerpt of a section a search returns.
const excerptRunes = 280

// Config locates the engine.
type Config struct {
	// Dir holds the document store and the full-text index. It is derived
	// data: it can be deleted and rebuilt from the sources.
	Dir string
}

// Engine indexes and searches the knowledge bases.
type Engine struct {
	codex      *amoxtli.Codex
	closers    []io.Closer
	extensions map[string]bool
}

// The files of the engine in its directory.
const (
	storeFile = "data.sqlite"
	indexDir  = "index.bleve"
)

// Reset removes the files of the engine from its directory, and nothing
// else: the directory may hold other things. The engine must be closed.
func Reset(dir string) error {
	for _, name := range []string{storeFile, storeFile + "-wal", storeFile + "-shm", storeFile + "-journal", indexDir} {
		if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
			return errors.WithStack(err)
		}
	}

	return nil
}

// Open opens the engine over cfg.Dir, creating it when needed.
func Open(ctx context.Context, cfg Config) (_ *Engine, err error) {
	if cfg.Dir == "" {
		return nil, errors.New("knowledge: no directory")
	}

	e := &Engine{extensions: map[string]bool{".md": true}}

	defer func() {
		if err != nil {
			_ = e.Close()
		}
	}()

	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return nil, errors.WithStack(err)
	}

	store, err := gormStore.NewSQLiteStore(filepath.Join(cfg.Dir, storeFile))
	if err != nil {
		return nil, errors.Wrap(err, "open the document store")
	}
	e.closers = append(e.closers, store)

	fulltext, err := bleveIndex.OpenOrCreate(ctx, filepath.Join(cfg.Dir, indexDir))
	if err != nil {
		return nil, errors.Wrap(err, "open the full-text index")
	}
	e.closers = append(e.closers, fulltext)

	text := textConverter{}
	converters := []convert.Converter{text}
	for _, ext := range text.SupportedExtensions() {
		e.extensions[ext] = true
	}

	if pdf := newPDFConverter(); pdf != nil {
		converters = append(converters, pdf)
		e.extensions[".pdf"] = true
	} else {
		slog.WarnContext(ctx, "pdftotext is not installed: knowledge bases will refuse PDF files")
	}

	codex, err := amoxtli.New(ctx,
		amoxtli.WithStore(store),
		amoxtli.WithIndexers(amoxtli.Indexer{ID: "fulltext", Index: fulltext, Weight: 1}),
		amoxtli.WithFileConverter(convert.NewRouted(converters...)),
		// No model takes part in indexing or searching.
		amoxtli.WithDisableHyDE(),
		amoxtli.WithDisableJudge(),
	)
	if err != nil {
		return nil, errors.Wrap(err, "create the codex")
	}
	e.codex = codex

	return e, nil
}

// Close stops the codex, then releases the index and the store.
func (e *Engine) Close() error {
	var first error

	if e.codex != nil {
		first = e.codex.Close()
	}

	for _, closer := range slices.Backward(e.closers) {
		if err := closer.Close(); err != nil && first == nil {
			first = err
		}
	}

	return errors.WithStack(first)
}

// Supports reports whether a file name has an extension the engine indexes.
func (e *Engine) Supports(filename string) bool {
	return e.extensions[strings.ToLower(filepath.Ext(filename))]
}

// Extensions lists the extensions the engine indexes.
func (e *Engine) Extensions() []string {
	out := make([]string, 0, len(e.extensions))
	for ext := range e.extensions {
		out = append(out, ext)
	}

	return out
}

// CreateCollection creates the engine collection of a base.
func (e *Engine) CreateCollection(ctx context.Context, label string) (string, error) {
	id, err := e.codex.CreateCollection(ctx, label)
	if err != nil {
		return "", errors.WithStack(err)
	}

	return string(id), nil
}

// DeleteCollection removes a collection with the documents indexed in it.
// Amoxtli keeps the documents of a deleted collection: they are removed
// first. An unknown collection is not an error.
func (e *Engine) DeleteCollection(ctx context.Context, id string) error {
	seen := map[model.DocumentID]bool{}

	for {
		documents, _, err := e.codex.ListDocuments(ctx, model.CollectionID(id), amoxtli.ListDocumentsOptions{Limit: 200})
		if errors.Is(err, amoxtli.ErrNotFound) {
			return nil
		}
		if err != nil {
			return errors.WithStack(err)
		}

		if len(documents) == 0 {
			break
		}

		for _, document := range documents {
			// A document that comes back was not deleted: stop rather
			// than loop.
			if seen[document.ID()] {
				return errors.Errorf("knowledge: document %s of collection %s cannot be deleted", document.ID(), id)
			}
			seen[document.ID()] = true

			if source := document.Source(); source != nil {
				err = e.codex.DeleteBySource(ctx, source)
			} else {
				err = e.codex.DeleteDocument(ctx, document.ID())
			}
			if err != nil && !errors.Is(err, amoxtli.ErrNotFound) {
				return errors.WithStack(err)
			}
		}
	}

	err := e.codex.DeleteCollection(ctx, model.CollectionID(id))
	if errors.Is(err, amoxtli.ErrNotFound) {
		return nil
	}

	return errors.WithStack(err)
}

// Index indexes a file within the call, under source, in a collection. The
// file name chooses the conversion: its extension must be supported.
func (e *Engine) Index(ctx context.Context, collection, source, filename string, r io.Reader) error {
	if !e.Supports(filename) {
		return errors.Wrapf(ErrUnsupported, "%q", filepath.Ext(filename))
	}

	sourceURL, err := url.Parse(source)
	if err != nil {
		return errors.WithStack(err)
	}

	// Amoxtli picks the conversion by a lower-case extension.
	name := strings.TrimSuffix(filename, filepath.Ext(filename)) + strings.ToLower(filepath.Ext(filename))

	if err := e.codex.IndexFileSync(ctx, model.CollectionID(collection), name, r,
		amoxtli.WithIndexFileSource(sourceURL)); err != nil {
		return errors.WithStack(err)
	}

	return nil
}

// Delete removes what was indexed under source. An unknown source is not an
// error.
func (e *Engine) Delete(ctx context.Context, source string) error {
	sourceURL, err := url.Parse(source)
	if err != nil {
		return errors.WithStack(err)
	}

	err = e.codex.DeleteBySource(ctx, sourceURL)
	if errors.Is(err, amoxtli.ErrNotFound) {
		return nil
	}

	return errors.WithStack(err)
}

// Search runs a full-text search restricted, before ranking, to the given
// collections. collections must not be empty: the engine would read an empty
// list as every collection.
func (e *Engine) Search(ctx context.Context, query string, collections []string, limit int, cursor string) ([]port.KnowledgeHit, string, error) {
	if len(collections) == 0 {
		return nil, "", errors.New("knowledge: search without collections")
	}

	// Amoxtli refuses a search that names a collection it does not know. A
	// base deleted in the meantime has nothing left to find: it is left
	// out.
	ids := make([]model.CollectionID, 0, len(collections))
	for _, id := range collections {
		_, err := e.codex.GetCollection(ctx, model.CollectionID(id))
		if errors.Is(err, amoxtli.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, "", errors.WithStack(err)
		}

		ids = append(ids, model.CollectionID(id))
	}

	if len(ids) == 0 {
		return []port.KnowledgeHit{}, "", nil
	}

	opts := []amoxtli.SearchOption{
		amoxtli.WithSearchMaxResults(limit),
		amoxtli.WithSearchCollections(ids...),
	}
	if cursor != "" {
		opts = append(opts, amoxtli.WithSearchCursor(cursor))
	}

	page, err := e.codex.SearchPage(ctx, query, opts...)
	if errors.Is(err, amoxtli.ErrInvalidCursor) || errors.Is(err, amoxtli.ErrCursorFilterMismatch) {
		return nil, "", ErrInvalidCursor
	}
	if err != nil {
		return nil, "", errors.WithStack(err)
	}

	var sectionIDs []model.SectionID
	for _, result := range page.Results {
		sectionIDs = append(sectionIDs, result.Sections...)
	}

	sections, err := e.codex.GetSectionsByIDs(ctx, sectionIDs)
	if err != nil {
		return nil, "", errors.WithStack(err)
	}

	hits := make([]port.KnowledgeHit, 0, len(page.Results))
	for _, result := range page.Results {
		if result.Source == nil {
			continue
		}

		source := *result.Source
		source.Fragment = ""

		ordered := append([]model.SectionID(nil), result.Sections...)
		if len(result.SectionScores) > 0 {
			sortByScore(ordered, result.SectionScores)
		}

		hit := port.KnowledgeHit{Source: source.String(), Score: result.Score}
		for _, id := range ordered {
			section, ok := sections[id]
			if !ok {
				continue
			}

			content, err := section.Content()
			if err != nil {
				return nil, "", errors.WithStack(err)
			}

			title, excerpt := summarize(string(content))
			hit.Sections = append(hit.Sections, port.KnowledgeHitSection{ID: string(id), Title: title, Excerpt: excerpt})
		}

		hits = append(hits, hit)
	}

	return hits, page.NextCursor, nil
}

// Sections returns the full text of the given sections, subsections
// included, with the source of their document. Unknown identifiers are left
// out.
func (e *Engine) Sections(ctx context.Context, ids []string) ([]port.KnowledgeSection, error) {
	sectionIDs := make([]model.SectionID, len(ids))
	for i, id := range ids {
		sectionIDs[i] = model.SectionID(id)
	}

	found, err := e.codex.GetSectionsByIDs(ctx, sectionIDs)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	out := make([]port.KnowledgeSection, 0, len(found))
	for _, id := range sectionIDs {
		section, ok := found[id]
		if !ok {
			continue
		}

		document := section.Document()
		if document == nil || document.Source() == nil {
			continue
		}

		source := *document.Source()
		source.Fragment = ""

		content, err := section.Content()
		if err != nil {
			return nil, errors.WithStack(err)
		}

		out = append(out, port.KnowledgeSection{ID: string(id), Source: source.String(), Content: string(content)})
	}

	return out, nil
}

func sortByScore(sections []model.SectionID, scores map[model.SectionID]float64) {
	for i := 1; i < len(sections); i++ {
		for j := i; j > 0 && scores[sections[j]] > scores[sections[j-1]]; j-- {
			sections[j], sections[j-1] = sections[j-1], sections[j]
		}
	}
}

// summarize splits a section into the text of its leading heading, if any,
// and an excerpt of what follows, on one line.
func summarize(content string) (title, excerpt string) {
	content = strings.TrimSpace(content)

	if first, rest, _ := strings.Cut(content, "\n"); strings.HasPrefix(first, "#") {
		title = strings.TrimSpace(strings.TrimLeft(first, "#"))
		content = rest
	}

	excerpt = strings.Join(strings.Fields(content), " ")
	if utf8.RuneCountInString(excerpt) > excerptRunes {
		excerpt = fmt.Sprintf("%s…", string([]rune(excerpt)[:excerptRunes]))
	}

	return title, excerpt
}
