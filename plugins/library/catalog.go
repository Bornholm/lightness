package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strconv"
	"time"

	"github.com/pkg/errors"
	bolt "go.etcd.io/bbolt"
)

func itoa(n int) string { return strconv.Itoa(n) }

// document is what the plugin knows of a file of a location.
type document struct {
	Location string `json:"location"`
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	Tag      string `json:"tag"`
	Hash     string `json:"hash,omitempty"`
	// Collections are the objects the document is in, sorted.
	Collections []string `json:"collections"`
	// Fault says why the document is not indexed, empty when it is.
	Fault string `json:"fault,omitempty"`
	// Retry has the next run try again even if the file did not change.
	Retry bool `json:"retry,omitempty"`
	// Scans tells that the OCR was there when the document was read. A PDF read
	// without it may miss pages: it is read again once the OCR is there.
	Scans bool `json:"scans,omitempty"`
	// Reader is the readerVersion of a document whose name has amoxtli read it.
	Reader int `json:"reader,omitempty"`
	// Unread is how many scanned pages the OCR could not read.
	Unread int `json:"unread,omitempty"`
	// Short tells that the end of a spreadsheet was left out.
	Short bool `json:"short,omitempty"`
	// Late is how many runs a slow or loaded machine kept from reading every
	// scanned page.
	Late int `json:"late,omitempty"`
}

func (d document) indexed() bool { return d.Fault == "" }

// id names a document for the engine and the agent. It says nothing of the
// location, and lasts as long as the file keeps its name.
func (d document) id() string { return documentID(d.Location, d.Name) }

func documentID(location, name string) string {
	sum := sha256.Sum256([]byte(location + "\x00" + name))

	return hex.EncodeToString(sum[:12])
}

var (
	bucketDocuments   = []byte("documents")
	bucketCollections = []byte("collections")
	bucketStarted     = []byte("started")
)

// catalog keeps the documents, and the collection of the engine each object
// has. A document is written once the engine has it: what a stop cut short is
// done again.
type catalog struct {
	db *bolt.DB
}

func openCatalog(path string) (*catalog, error) {
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: 5 * time.Second})
	if err != nil {
		return nil, errors.Wrap(err, "open the catalog")
	}

	err = db.Update(func(tx *bolt.Tx) error {
		for _, name := range [][]byte{bucketDocuments, bucketCollections, bucketStarted} {
			if _, err := tx.CreateBucketIfNotExists(name); err != nil {
				return err
			}
		}

		return nil
	})
	if err != nil {
		_ = db.Close()

		return nil, errors.WithStack(err)
	}

	return &catalog{db: db}, nil
}

func (c *catalog) close() error { return c.db.Close() }

func (c *catalog) documents() (map[string]document, error) {
	documents := map[string]document{}

	err := c.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketDocuments).ForEach(func(id, value []byte) error {
			var d document
			if err := json.Unmarshal(value, &d); err != nil {
				return err
			}
			documents[string(id)] = d

			return nil
		})
	})

	return documents, errors.WithStack(err)
}

// document returns a document by its identifier. Found is false for one the
// catalog does not have.
func (c *catalog) document(id string) (d document, found bool, err error) {
	err = c.db.View(func(tx *bolt.Tx) error {
		value := tx.Bucket(bucketDocuments).Get([]byte(id))
		if value == nil {
			return nil
		}
		found = true

		return json.Unmarshal(value, &d)
	})

	return d, found, errors.WithStack(err)
}

func (c *catalog) save(d document) error {
	slices.Sort(d.Collections)
	value, err := json.Marshal(d)
	if err != nil {
		return errors.WithStack(err)
	}

	return errors.WithStack(c.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketDocuments).Put([]byte(d.id()), value)
	}))
}

func (c *catalog) forget(id string) error {
	return errors.WithStack(c.db.Update(func(tx *bolt.Tx) error {
		if err := tx.Bucket(bucketStarted).Delete([]byte(id)); err != nil {
			return err
		}

		return tx.Bucket(bucketDocuments).Delete([]byte(id))
	}))
}

// started is the reading of a document that has not come to an end: the
// process died on it. An error, or a clean stop, does not count.
type started struct {
	Size  int64  `json:"size"`
	Tag   string `json:"tag"`
	Count int    `json:"count"`
}

// begin notes that the plugin starts on a document, and returns how many times
// it did without coming to an end, this one included. A changed file counts
// from one again.
func (c *catalog) begin(d document) (int, error) {
	now := started{Size: d.Size, Tag: d.Tag, Count: 1}

	err := c.db.Update(func(tx *bolt.Tx) error {
		bucket, id := tx.Bucket(bucketStarted), []byte(d.id())
		if value := bucket.Get(id); value != nil {
			var before started
			if err := json.Unmarshal(value, &before); err != nil {
				return err
			}
			if before.Size == d.Size && before.Tag == d.Tag {
				now.Count += before.Count
			}
		}
		value, err := json.Marshal(now)
		if err != nil {
			return err
		}

		return bucket.Put(id, value)
	})

	return now.Count, errors.WithStack(err)
}

// cancel takes back the last begin of a document, which the plugin did not read
// to its end: the times the process died on it still count.
func (c *catalog) cancel(d document, starts int) error {
	if starts <= 1 {
		return c.end(d.id())
	}
	value, err := json.Marshal(started{Size: d.Size, Tag: d.Tag, Count: starts - 1})
	if err != nil {
		return errors.WithStack(err)
	}

	return errors.WithStack(c.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketStarted).Put([]byte(d.id()), value)
	}))
}

// end notes that the plugin is done with a document.
func (c *catalog) end(id string) error {
	return errors.WithStack(c.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketStarted).Delete([]byte(id))
	}))
}

// collections returns the collection of the engine of each object.
func (c *catalog) collections() (map[string]string, error) {
	collections := map[string]string{}

	err := c.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketCollections).ForEach(func(object, id []byte) error {
			collections[string(object)] = string(id)

			return nil
		})
	})

	return collections, errors.WithStack(err)
}

func (c *catalog) saveCollection(object, id string) error {
	return errors.WithStack(c.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketCollections).Put([]byte(object), []byte(id))
	}))
}

func (c *catalog) forgetCollection(object string) error {
	return errors.WithStack(c.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketCollections).Delete([]byte(object))
	}))
}
