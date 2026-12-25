package main

import (
	"context"
	"io"
	"log/slog"
	"net/url"
	"path/filepath"
	"slices"
	"strings"

	"github.com/blevesearch/bleve/v2/analysis"
	"github.com/blevesearch/bleve/v2/analysis/lang/fr"
	"github.com/bornholm/amoxtli"
	search "github.com/bornholm/amoxtli/index"
	bleveindex "github.com/bornholm/amoxtli/index/bleve"
	vectorindex "github.com/bornholm/amoxtli/index/sqlitevec"
	gormstore "github.com/bornholm/amoxtli/ingest/gorm"
	"github.com/bornholm/amoxtli/model"
	"github.com/pkg/errors"
)

// engine is amoxtli over one directory: full text, and by meaning when there
// is a model.
type engine struct {
	codex   *amoxtli.Codex
	closers []io.Closer
}

func openEngine(ctx context.Context, dir string, vectors *embeddings) (_ *engine, err error) {
	e := &engine{}
	defer func() {
		if err != nil {
			_ = e.close()
		}
	}()

	// This build of SQLite is chosen before the first connection.
	vectorindex.EnsureVecWASM()

	store, err := gormstore.NewSQLiteStore(filepath.Join(dir, "documents.sqlite"))
	if err != nil {
		return nil, errors.Wrap(err, "open the documents")
	}
	e.closers = append(e.closers, store)

	fulltext, err := bleveindex.OpenOrCreate(ctx, filepath.Join(dir, "fulltext.bleve"))
	if err != nil {
		return nil, errors.Wrap(err, "open the full-text index")
	}
	e.closers = append(e.closers, fulltext)

	indexers := []amoxtli.Indexer{{ID: "fulltext", Index: words{fulltext}, Weight: 1}}

	if vectors != nil {
		index, err := vectorindex.NewIndexAtPath(filepath.Join(dir, "vectors.sqlite"), vectors,
			vectorindex.WithEmbeddingsModel(vectors.cache.model),
			vectorindex.WithVectorSize(vectors.model.Dimension()),
			vectorindex.WithMaxWords(500),
			// No cache of the vectors: the OCR needs the memory more. Over 54,000
			// vectors, a search takes 29 ms without it, and 16 ms with its
			// default 64 MiB.
			vectorindex.WithVectorCacheSize(-1),
		)
		if err != nil {
			return nil, errors.Wrap(err, "open the vectors")
		}
		e.closers = append(e.closers, index)
		indexers = append(indexers, amoxtli.Indexer{ID: "vectors", Index: index, Weight: 1})
	}

	// No step of a search or of the indexing calls an LLM.
	e.codex, err = amoxtli.New(ctx, amoxtli.WithStore(store), amoxtli.WithIndexers(indexers...), amoxtli.WithDisableHyDE(), amoxtli.WithDisableJudge())

	return e, errors.WithStack(err)
}

func (e *engine) close() error {
	var first error
	if e.codex != nil {
		first = e.codex.Close()
	}
	for _, closer := range slices.Backward(e.closers) {
		if err := closer.Close(); err != nil && first == nil {
			first = err
		}
	}

	return first
}

// words is the full-text index without the empty words of French in the
// questions. amoxtli drops the ones of the language it detects, and does not
// see that a question as short as "plan de charge" is in French: "de" would
// bring up unrelated documents.
type words struct{ *fulltextIndex }

// The embedded field cannot have the name of a method.
type fulltextIndex = bleveindex.Index

func (w words) Search(ctx context.Context, query string, options search.SearchOptions) ([]*search.SearchResult, error) {
	return w.fulltextIndex.Search(ctx, withoutEmptyWords(query), options)
}

var emptyWords = func() analysis.TokenMap {
	list := analysis.NewTokenMap()
	if err := list.LoadBytes(fr.FrenchStopWords); err != nil {
		panic(err)
	}

	return list
}()

// withoutEmptyWords returns the query as it is when nothing else is in it.
func withoutEmptyWords(query string) string {
	var kept []string
	for word := range strings.FieldsSeq(query) {
		if !emptyWords[strings.ToLower(strings.Trim(word, ".,;:!?\"«»()"))] {
			kept = append(kept, word)
		}
	}
	if len(kept) == 0 {
		return query
	}

	return strings.Join(kept, " ")
}

func source(id string) *url.URL { return &url.URL{Scheme: "doc", Path: "/" + id} }

func (e *engine) createCollection(ctx context.Context, label string) (string, error) {
	id, err := e.codex.CreateCollection(ctx, label)

	return string(id), errors.WithStack(err)
}

func (e *engine) deleteCollection(ctx context.Context, id string) error {
	return ignoreMissing(e.codex.DeleteCollection(ctx, model.CollectionID(id)))
}

func ignoreMissing(err error) error {
	if errors.Is(err, amoxtli.ErrNotFound) {
		return nil
	}

	return errors.WithStack(err)
}

func collectionIDs(ids []string) []model.CollectionID {
	out := make([]model.CollectionID, len(ids))
	for i, id := range ids {
		out[i] = model.CollectionID(id)
	}

	return out
}

// index replaces a document with its Markdown. onSection is called before each
// section is computed.
func (e *engine) index(ctx context.Context, id, markdown string, collections []string, onSection func()) error {
	// What a stop left of the document goes first.
	if err := e.remove(ctx, id); err != nil {
		return err
	}

	ids := collectionIDs(collections)

	return errors.WithStack(e.codex.IndexFileSync(indexing(ctx, onSection), ids[0], "document.md", strings.NewReader(markdown),
		amoxtli.WithIndexFileSource(source(id)), amoxtli.WithIndexFileCollections(ids...)))
}

// move changes the collections of a document. Its vectors are in the cache.
// SetDocumentCollections of amoxtli v0.21.1 would do it too, but it loads the
// document without its subsections, and only the first level would be found.
func (e *engine) move(ctx context.Context, id string, collections []string, onSection func()) error {
	markdown, err := e.content(ctx, id)
	if err != nil {
		return err
	}

	return e.index(ctx, id, markdown, collections, onSection)
}

func (e *engine) remove(ctx context.Context, id string) error {
	return ignoreMissing(e.codex.DeleteBySource(ctx, source(id)))
}

// hit is a document that answers a question, with its best sections first.
type hit struct {
	ID       string
	Score    float64
	Sections []string
}

// search looks in the given collections only, before any ranking. The engine
// takes an empty list for all of them: it is refused here.
func (e *engine) search(ctx context.Context, query string, collections []string, limit int) ([]hit, error) {
	if len(collections) == 0 {
		return nil, errors.New("a search needs collections")
	}

	results, err := e.codex.Search(ctx, query, amoxtli.WithSearchMaxResults(limit), amoxtli.WithSearchCollections(collectionIDs(collections)...))
	if err != nil {
		return nil, errors.WithStack(err)
	}

	hits := make([]hit, 0, len(results))
	for _, result := range results {
		if result.Source == nil {
			continue
		}

		sections := slices.Clone(result.Sections)
		slices.SortStableFunc(sections, func(a, b model.SectionID) int {
			switch x, y := result.SectionScores[a], result.SectionScores[b]; {
			case x > y:
				return -1
			case x < y:
				return 1
			}

			return 0
		})

		h := hit{ID: strings.TrimPrefix(result.Source.Path, "/"), Score: result.Score}
		for _, id := range sections {
			h.Sections = append(h.Sections, string(id))
		}
		hits = append(hits, h)
	}

	return hits, nil
}

// texts returns the text of sections, in the order asked.
func (e *engine) texts(ctx context.Context, ids []string) ([]string, error) {
	keys := make([]model.SectionID, len(ids))
	for i, id := range ids {
		keys[i] = model.SectionID(id)
	}

	sections, err := e.codex.GetSectionsByIDs(ctx, keys)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	var texts []string
	for _, key := range keys {
		section, ok := sections[key]
		if !ok {
			continue
		}
		content, err := section.Content()
		if err != nil {
			return nil, errors.WithStack(err)
		}
		texts = append(texts, string(content))
	}

	return texts, nil
}

// content returns the Markdown of a document.
func (e *engine) content(ctx context.Context, id string) (string, error) {
	d, err := e.codex.GetDocumentBySource(ctx, source(id))
	if err != nil {
		return "", errors.WithStack(err)
	}
	content, err := d.Content()

	return string(content), errors.WithStack(err)
}

func warn(message string, err error) { slog.Warn(message, slog.Any("error", err)) }
