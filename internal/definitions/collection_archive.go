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
}

// archiveEntry is a file of a collection as the archive holds it.
type archiveEntry struct {
	name    string
	size    int64
	modTime time.Time
}

// collectionEntries lists the regular files of a collection with what
// tells that one changed, sorted. Links are not followed.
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
			if entry != nil && entry.IsDir() {
				return fs.SkipDir
			}

			return nil
		case entry.IsDir() && entry.Name() == ".git":
			return fs.SkipDir
		case entry.IsDir(), !entry.Type().IsRegular(), entry.Name() == ".git":
			return nil
		case len(entries) >= MaxCollectionEntries:
			return ErrCollectionArchiveTooLarge
		}

		info, err := entry.Info()
		if err != nil {
			return nil
		}

		entries = append(entries, archiveEntry{name: name, size: info.Size(), modTime: info.ModTime()})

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

	gz, err := gzip.NewWriterLevel(&buffer, gzip.BestCompression)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	writer := tar.NewWriter(gz)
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

	return &CollectionArchive{Data: buffer.Bytes(), SHA256: hex.EncodeToString(sum[:])}, nil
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

// CollectionArchives packs collections for the shell, and keeps the last
// archive of each until one of its files changes. Its zero value is ready.
type CollectionArchives struct {
	mutex    sync.Mutex
	archives map[string]cachedArchive
}

type cachedArchive struct {
	fingerprint string
	archive     *CollectionArchive
}

// fingerprint names the files of a collection as they are now: their
// names, sizes and dates.
func fingerprint(entries []archiveEntry) string {
	var b strings.Builder

	for _, entry := range entries {
		fmt.Fprintf(&b, "%s\x00%d\x00%d\n", entry.name, entry.size, entry.modTime.UnixNano())
	}

	sum := sha256.Sum256([]byte(b.String()))

	return hex.EncodeToString(sum[:])
}

// Archive returns the archive of a collection of the directory root, packed
// anew when one of its files changed.
func (c *CollectionArchives) Archive(root, key string) (*CollectionArchive, error) {
	entries, err := collectionEntries(root, key)
	if err != nil {
		return nil, err
	}

	print := fingerprint(entries)
	cacheKey := root + "\x00" + key

	c.mutex.Lock()
	cached, ok := c.archives[cacheKey]
	c.mutex.Unlock()

	if ok && cached.fingerprint == print {
		return cached.archive, nil
	}

	archive, err := packCollection(root, key, entries)
	if err != nil {
		return nil, err
	}

	c.mutex.Lock()
	if c.archives == nil {
		c.archives = map[string]cachedArchive{}
	}

	c.archives[cacheKey] = cachedArchive{fingerprint: print, archive: archive}
	c.mutex.Unlock()

	return archive, nil
}
