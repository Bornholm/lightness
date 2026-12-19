package definitions

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pkg/errors"

	"github.com/bornholm/lightness/internal/core/model"
)

// ErrCollectionArchiveTooLarge is returned for a collection that does not fit
// a base of the shell: more than model.MaxShellModuleBytes once packed, or
// model.MaxShellModuleBaseBytes once unpacked.
var ErrCollectionArchiveTooLarge = errors.New("collection: too large to mount in the shell")

// CollectionArchive is a collection packed as the shell unpacks a base: a
// gzipped tar of its regular files, without what git keeps for itself.
type CollectionArchive struct {
	Data []byte
	// SHA256 names the content: the page fetches the archive by it.
	SHA256 string
	// Unpacked is the size of the tar the shell unpacks, headers included.
	Unpacked int64
}

// archiveEntry is a file of a collection as the archive holds it.
type archiveEntry struct {
	name    string
	size    int64
	modTime time.Time
	// changed is the time the file last changed on the disk, its ctime,
	// which a copy that keeps the date of the file still moves. Zero
	// where the system does not give it.
	changed int64
}

// collectionEntries lists the regular files of a collection with what
// tells that one changed, sorted. Links are not followed. A file or a
// directory that cannot be read fails the listing: an archive without it
// would be served as the collection.
func collectionEntries(root, key string) ([]archiveEntry, error) {
	dir, err := openCollection(root, key)
	if err != nil {
		return nil, err
	}

	defer func() { _ = dir.Close() }()

	var entries []archiveEntry

	err = fs.WalkDir(dir.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case entry.IsDir() && entry.Name() == ".git":
			return fs.SkipDir
		case entry.IsDir(), !entry.Type().IsRegular(), entry.Name() == ".git":
			return nil
		case len(entries) >= MaxCollectionEntries:
			return ErrCollectionArchiveTooLarge
		}

		info, err := entry.Info()
		if err != nil {
			return err
		}

		entries = append(entries, archiveEntry{name: name, size: info.Size(), modTime: info.ModTime(), changed: changeTime(info)})

		return nil
	})
	if err != nil {
		return nil, err
	}

	sort.Slice(entries, func(i, j int) bool { return entries[i].name < entries[j].name })

	return entries, nil
}

// packCollection writes the files of a collection into a gzipped tar. The
// same files give the same bytes: entries are sorted, and carry neither
// date nor owner.
func packCollection(root, key string, entries []archiveEntry) (*CollectionArchive, error) {
	var unpacked int64

	for _, entry := range entries {
		// A header takes a block of 512 bytes, the content whole blocks.
		// The directories and long names add more, which the writer below
		// counts: this only refuses early what cannot fit.
		unpacked += 512 + (entry.size+511)/512*512
	}

	if unpacked > model.MaxShellModuleBaseBytes {
		return nil, ErrCollectionArchiveTooLarge
	}

	dir, err := openCollection(root, key)
	if err != nil {
		return nil, err
	}

	defer func() { _ = dir.Close() }()

	var buffer bytes.Buffer

	// The archive stops as soon as it passes the bound, not once packed.
	gz, err := gzip.NewWriterLevel(&boundedWriter{buffer: &buffer, max: model.MaxShellModuleBytes}, gzip.BestCompression)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	// The tar itself is bounded too: the shell refuses a base whose
	// archive holds more, headers of directories and long names included.
	tarred := &countingWriter{writer: gz, max: model.MaxShellModuleBaseBytes}
	writer := tar.NewWriter(tarred)
	written := map[string]bool{}

	for _, entry := range entries {
		file, err := dir.Open(entry.name)
		if err != nil {
			return nil, errors.WithStack(err)
		}

		content, err := io.ReadAll(io.LimitReader(file, entry.size+1))
		_ = file.Close()

		if err != nil {
			return nil, errors.WithStack(err)
		}

		// The file changed since it was listed: the next request packs
		// it again.
		if int64(len(content)) != entry.size {
			return nil, errors.Errorf("collection %q: %s changed while it was packed", key, entry.name)
		}

		// The directories come before their files, for a reader that
		// creates them as it goes.
		if err := writeDirectories(writer, entry.name, written); err != nil {
			return nil, err
		}

		header := &tar.Header{Name: entry.name, Mode: 0o644, Size: entry.size, Typeflag: tar.TypeReg, Format: tar.FormatPAX}
		if err := writer.WriteHeader(header); err != nil {
			return nil, errors.WithStack(err)
		}

		if _, err := writer.Write(content); err != nil {
			return nil, errors.WithStack(err)
		}
	}

	if err := writer.Close(); err != nil {
		return nil, errors.WithStack(err)
	}

	if err := gz.Close(); err != nil {
		return nil, errors.WithStack(err)
	}

	if buffer.Len() > model.MaxShellModuleBytes {
		return nil, ErrCollectionArchiveTooLarge
	}

	sum := sha256.Sum256(buffer.Bytes())

	return &CollectionArchive{Data: buffer.Bytes(), SHA256: hex.EncodeToString(sum[:]), Unpacked: tarred.count}, nil
}

// writeDirectories writes the directories that lead to name and that
// written does not hold yet, the outermost first, and adds them to it.
func writeDirectories(writer *tar.Writer, name string, written map[string]bool) error {
	var missing []string

	for parent := path.Dir(name); parent != "." && !written[parent]; parent = path.Dir(parent) {
		missing = append(missing, parent)
	}

	for i := len(missing) - 1; i >= 0; i-- {
		header := &tar.Header{Name: missing[i] + "/", Mode: 0o755, Typeflag: tar.TypeDir, Format: tar.FormatPAX}
		if err := writer.WriteHeader(header); err != nil {
			return errors.WithStack(err)
		}

		written[missing[i]] = true
	}

	return nil
}

// boundedWriter refuses to grow past max bytes.
type boundedWriter struct {
	buffer *bytes.Buffer
	max    int
}

func (w *boundedWriter) Write(p []byte) (int, error) {
	if w.buffer.Len()+len(p) > w.max {
		return 0, ErrCollectionArchiveTooLarge
	}

	return w.buffer.Write(p)
}

// countingWriter counts what goes through it, and refuses to pass max
// bytes.
type countingWriter struct {
	writer io.Writer
	count  int64
	max    int64
}

func (w *countingWriter) Write(p []byte) (int, error) {
	if w.count+int64(len(p)) > w.max {
		return 0, ErrCollectionArchiveTooLarge
	}

	n, err := w.writer.Write(p)
	w.count += int64(n)

	return n, err
}

// DefaultArchiveRecheck is how long an archive is served without looking
// at the files again: the sessions of every user list it, and a collection
// holds up to MaxCollectionEntries files to stat.
const DefaultArchiveRecheck = 5 * time.Second

// CollectionArchives packs collections for the shell, and keeps the last
// archive of each, or the reason it could not be packed, until one of its
// files changes. Its zero value is ready.
type CollectionArchives struct {
	// Now defaults to time.Now.
	Now func() time.Time
	// Recheck defaults to DefaultArchiveRecheck. A negative value looks at
	// the files on every call.
	Recheck time.Duration

	mutex   sync.Mutex
	entries map[string]*cachedArchive
}

// cachedArchive is the state of one collection. Its mutex is held while
// the collection is checked or packed, so that the requests that need it
// at once pack it once.
type cachedArchive struct {
	mutex       sync.Mutex
	fingerprint string
	checkedAt   time.Time
	archive     *CollectionArchive
	err         error
}

func (c *CollectionArchives) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}

	return time.Now()
}

// fingerprint names the files of a collection as they are now: their
// names, sizes and dates.
func fingerprint(entries []archiveEntry) string {
	var b strings.Builder

	for _, entry := range entries {
		fmt.Fprintf(&b, "%s\x00%d\x00%d\x00%d\n", entry.name, entry.size, entry.modTime.UnixNano(), entry.changed)
	}

	sum := sha256.Sum256([]byte(b.String()))

	return hex.EncodeToString(sum[:])
}

// entry returns the state of a collection, created on first use.
func (c *CollectionArchives) entry(cacheKey string) *cachedArchive {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	if c.entries == nil {
		c.entries = map[string]*cachedArchive{}
	}

	entry, ok := c.entries[cacheKey]
	if !ok {
		entry = &cachedArchive{}
		c.entries[cacheKey] = entry
	}

	return entry
}

// forget drops the state of a collection that left the directory.
func (c *CollectionArchives) forget(cacheKey string) {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	delete(c.entries, cacheKey)
}

// Retain drops the archives of the collections of the directory root that
// keys does not name, such as one an administrator turned off: the cache
// keeps only what a session may still ask for.
func (c *CollectionArchives) Retain(root string, keys []string) {
	kept := make(map[string]bool, len(keys))
	for _, key := range keys {
		kept[root+"\x00"+key] = true
	}

	prefix := root + "\x00"

	c.mutex.Lock()
	defer c.mutex.Unlock()

	for cacheKey := range c.entries {
		if strings.HasPrefix(cacheKey, prefix) && !kept[cacheKey] {
			delete(c.entries, cacheKey)
		}
	}
}

// Archive returns the archive of a collection of the directory root. The
// files are looked at again past Recheck, and packed anew when one
// changed. A collection too large to mount is not packed again until one
// of its files changes: the same error comes back. Any other failure is
// tried again at the next look.
func (c *CollectionArchives) Archive(root, key string) (*CollectionArchive, error) {
	cacheKey := root + "\x00" + key
	state := c.entry(cacheKey)

	state.mutex.Lock()
	defer state.mutex.Unlock()

	recheck := c.Recheck
	if recheck == 0 {
		recheck = DefaultArchiveRecheck
	}

	now := c.now()
	if !state.checkedAt.IsZero() && now.Sub(state.checkedAt) < recheck {
		return state.archive, state.err
	}

	entries, err := collectionEntries(root, key)
	if errors.Is(err, ErrCollectionNotFound) {
		c.forget(cacheKey)

		return nil, err
	}

	if err != nil {
		// A file that cannot be read now may be readable at the next
		// look: nothing is remembered but the time.
		state.checkedAt, state.archive, state.err, state.fingerprint = now, nil, err, ""

		return nil, err
	}

	print := fingerprint(entries)
	state.checkedAt = now

	if print == state.fingerprint {
		return state.archive, state.err
	}

	state.archive, state.err = packCollection(root, key, entries)

	// Only a collection too large stays so while its files do not change.
	// Another failure, such as a file that changed or could not be read
	// while it was packed, may pass at the next look.
	state.fingerprint = ""
	if state.err == nil || errors.Is(state.err, ErrCollectionArchiveTooLarge) {
		state.fingerprint = print
	}

	return state.archive, state.err
}
