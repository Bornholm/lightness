package main

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"math"
	"regexp"
	"time"

	"github.com/bornholm/genai/llm"
	"github.com/bornholm/indecis"
	"github.com/pkg/errors"
	bolt "go.etcd.io/bbolt"
)

// embedder gives the vector of a text.
type embedder interface {
	Dimension() int
	Embed(ctx context.Context, texts ...string) ([][]float32, error)
}

// openModel opens the model of a directory. Threads bounds the processors it
// takes.
func openModel(dir string, threads int) (embedder, error) {
	// A section holds 500 words at most, which 1024 tokens cover.
	return indecis.Open(dir, indecis.WithMaxLen(1024), indecis.WithInt8(), indecis.WithThreads(threads))
}

// headingMarkers are removed from what the model reads: they cost it
// measurable quality.
var headingMarkers = regexp.MustCompile(`(?m)^#{1,6} +`)

type indexingKey struct{}

// indexing marks the work whose vectors are worth keeping: the ones of the
// documents, not of the questions.
func indexing(ctx context.Context, onSection func()) context.Context {
	return context.WithValue(ctx, indexingKey{}, onSection)
}

// embeddings serves the engine of amoxtli, one section at a time, and keeps
// the vectors computed: a document that moves or changes in part costs only
// its new sections. The other methods of the client are never called.
type embeddings struct {
	llm.Client
	model embedder
	cache *vectorCache
}

func (e *embeddings) Embeddings(ctx context.Context, inputs []string, _ ...llm.EmbeddingsOptionFunc) (llm.EmbeddingsResponse, error) {
	onSection, keep := ctx.Value(indexingKey{}).(func())
	vectors := make(vectorsResponse, len(inputs))

	for i, input := range inputs {
		text := headingMarkers.ReplaceAllString(input, "")

		var vector []float32
		if keep {
			onSection()

			var err error
			if vector, err = e.cache.get(text); err != nil {
				return nil, err
			}
		}

		if vector == nil {
			computed, err := e.model.Embed(ctx, text)
			if err != nil {
				return nil, errors.WithStack(err)
			}
			vector = computed[0]

			if keep {
				if err := e.cache.put(text, vector); err != nil {
					return nil, err
				}
			}
		}

		vectors[i] = make([]float64, len(vector))
		for j, x := range vector {
			vectors[i][j] = float64(x)
		}
	}

	return vectors, nil
}

type vectorsResponse [][]float64

func (r vectorsResponse) Embeddings() [][]float64    { return r }
func (r vectorsResponse) Usage() llm.EmbeddingsUsage { return llm.NewEmbeddingsUsage(0, 0) }

// maxCachedVectors bounds a generation of the cache: about 150 MiB with 384
// dimensions.
const maxCachedVectors = 100_000

var (
	bucketRecent = []byte("recent")
	bucketOlder  = []byte("older")
)

// vectorCache keeps vectors by text, for one model. It holds two generations:
// a full one becomes the older, and what is still used moves to the recent.
type vectorCache struct {
	db    *bolt.DB
	model string
	max   int
	count int
}

func openVectorCache(path, model string) (*vectorCache, error) {
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: 5 * time.Second})
	if err != nil {
		return nil, errors.Wrap(err, "open the cache of vectors")
	}

	c := &vectorCache{db: db, model: model, max: maxCachedVectors}
	err = db.Update(func(tx *bolt.Tx) error {
		recent, err := tx.CreateBucketIfNotExists(bucketRecent)
		if err != nil {
			return err
		}
		c.count = recent.Stats().KeyN
		_, err = tx.CreateBucketIfNotExists(bucketOlder)

		return err
	})
	if err != nil {
		_ = db.Close()

		return nil, errors.WithStack(err)
	}

	return c, nil
}

func (c *vectorCache) key(text string) []byte {
	sum := sha256.Sum256([]byte(c.model + "\x00" + text))

	return sum[:]
}

func (c *vectorCache) get(text string) ([]float32, error) {
	key := c.key(text)
	var (
		vector []float32
		older  bool
	)

	err := c.db.View(func(tx *bolt.Tx) error {
		value := tx.Bucket(bucketRecent).Get(key)
		if value == nil {
			value = tx.Bucket(bucketOlder).Get(key)
			older = value != nil
		}
		for i := 0; i+4 <= len(value); i += 4 {
			vector = append(vector, math.Float32frombits(binary.LittleEndian.Uint32(value[i:])))
		}

		return nil
	})
	if err != nil {
		return nil, errors.WithStack(err)
	}
	if older {
		return vector, c.put(text, vector)
	}

	return vector, nil
}

func (c *vectorCache) put(text string, vector []float32) error {
	value := make([]byte, 0, 4*len(vector))
	for _, x := range vector {
		value = binary.LittleEndian.AppendUint32(value, math.Float32bits(x))
	}

	return errors.WithStack(c.db.Update(func(tx *bolt.Tx) error {
		if c.count >= c.max {
			if err := c.rotate(tx); err != nil {
				return err
			}
		}
		c.count++

		return tx.Bucket(bucketRecent).Put(c.key(text), value)
	}))
}

// rotate makes the recent vectors the older ones, and drops those.
func (c *vectorCache) rotate(tx *bolt.Tx) error {
	if err := tx.DeleteBucket(bucketOlder); err != nil {
		return err
	}
	older, err := tx.CreateBucket(bucketOlder)
	if err != nil {
		return err
	}
	if err := tx.Bucket(bucketRecent).ForEach(older.Put); err != nil {
		return err
	}
	if err := tx.DeleteBucket(bucketRecent); err != nil {
		return err
	}
	c.count = 0
	_, err = tx.CreateBucket(bucketRecent)

	return err
}

func (c *vectorCache) close() error { return c.db.Close() }
