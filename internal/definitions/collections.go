package definitions

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"
)

// A collection is a tree of files the extensions read: design systems, a
// set of document models, reference data. The server knows nothing of what
// it holds. Its directory is served as it is, so it can be the clone of
// another repository, and its optional manifest sits beside it.
//
//	collections/<key>/...       the files, as they are
//	collections/<key>.yaml      name, description, kind
const (
	CollectionsDir = "collections"

	// MaxCollectionEntries bounds the listing of one collection.
	MaxCollectionEntries = 50_000
	// MaxCollectionFileBytes bounds one file read from a collection.
	MaxCollectionFileBytes = 4 << 20
)

// ErrCollectionNotFound is returned for a collection, or a file of one,
// that the directory does not hold or does not serve.
var ErrCollectionNotFound = errors.New("collection: not found")

// ErrCollectionTooLarge is returned for a file past MaxCollectionFileBytes.
var ErrCollectionTooLarge = errors.New("collection: file too large")

// Collection is a collection as the directory describes it.
type Collection struct {
	Key         string
	Name        string
	Description string
	// Kind says what the collection holds, for the extensions that look
	// for it: "design" for one. It has the form of a key, and may be
	// empty.
	Kind   string
	Digest string
}

// CollectionFile is one file of a collection.
type CollectionFile struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}

type collectionManifest struct {
	Name        string `yaml:"name,omitempty"`
	Description string `yaml:"description,omitempty"`
	Kind        string `yaml:"kind,omitempty"`
}

// collection reads the manifest of a collection. The files are not read:
// they are served from the directory, as they are when asked for.
func (l *loader) collection(key string) (Collection, bool) {
	collection := Collection{Key: key, Name: key}
	where := path.Join(CollectionsDir, key+".yaml")

	if _, err := os.Lstat(filepath.Join(l.root, filepath.FromSlash(where))); err == nil {
		data, ok := l.read(where, maxManifestBytes)
		if !ok {
			return collection, false
		}

		var manifest collectionManifest
		if !l.manifest(where, data, &manifest) {
			return collection, false
		}

		if name := strings.TrimSpace(manifest.Name); name != "" {
			collection.Name = name
		}

		collection.Description, collection.Kind = strings.TrimSpace(manifest.Description), strings.TrimSpace(manifest.Kind)
	}

	ok := true

	if utf8.RuneCountInString(collection.Name) > 120 {
		l.problem(where, "le nom dépasse 120 caractères")

		ok = false
	}

	if utf8.RuneCountInString(collection.Description) > MaxDescription {
		l.problem(where, "la description dépasse %d caractères", MaxDescription)

		ok = false
	}

	if collection.Kind != "" && !Key.MatchString(collection.Kind) {
		l.problem(where, "kind doit être fait de minuscules, de chiffres, de « - » et de « _ »")

		ok = false
	}

	collection.Digest = digest(collection.Name, collection.Description, collection.Kind)

	return collection, ok
}

// Collections reads the collections of the directory as they are now. One
// whose manifest is wrong is left out and named in the problems: the others
// are still served.
func Collections(root string) (collections []Collection, problems []string) {
	l := &loader{root: root}

	for _, key := range l.entries(CollectionsDir, Key) {
		if collection, ok := l.collection(key); ok {
			collections = append(collections, collection)
		}
	}

	return collections, l.problems
}

// hidden tells whether a path of a collection is not served: what git
// keeps for itself.
func hidden(name string) bool {
	for part := range strings.SplitSeq(name, "/") {
		if part == ".git" {
			return true
		}
	}

	return false
}

// openCollection opens the directory of a collection. What it returns
// never reads outside that directory, links included.
func openCollection(root, key string) (*os.Root, error) {
	if !Key.MatchString(key) {
		return nil, ErrCollectionNotFound
	}

	dir, err := os.OpenRoot(filepath.Join(root, CollectionsDir, key))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrCollectionNotFound
		}

		return nil, err
	}

	return dir, nil
}

// CollectionFiles lists the regular files of a collection, sorted. truncated
// tells that the collection holds more than MaxCollectionEntries.
func CollectionFiles(root, key string) (files []CollectionFile, truncated bool, err error) {
	dir, err := openCollection(root, key)
	if err != nil {
		return nil, false, err
	}

	defer func() { _ = dir.Close() }()

	files = []CollectionFile{}

	err = fs.WalkDir(dir.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			// A directory that cannot be read is left out, not fatal.
			if entry != nil && entry.IsDir() {
				return fs.SkipDir
			}

			return nil
		}

		if entry.IsDir() {
			if entry.Name() == ".git" {
				return fs.SkipDir
			}

			return nil
		}

		// Links are not followed: a collection serves its own files.
		if !entry.Type().IsRegular() || entry.Name() == ".git" {
			return nil
		}

		if len(files) >= MaxCollectionEntries {
			truncated = true

			return fs.SkipAll
		}

		info, err := entry.Info()
		if err != nil {
			return nil
		}

		files = append(files, CollectionFile{Path: name, Size: info.Size()})

		return nil
	})
	if err != nil {
		return nil, false, err
	}

	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })

	return files, truncated, nil
}

// CollectionRead reads one regular file of a collection, by its clean
// relative path with slashes.
func CollectionRead(root, key, name string) ([]byte, error) {
	if name == "" || !fs.ValidPath(name) || name == "." || hidden(name) {
		return nil, ErrCollectionNotFound
	}

	dir, err := openCollection(root, key)
	if err != nil {
		return nil, err
	}

	defer func() { _ = dir.Close() }()

	local := filepath.FromSlash(name)

	// No link is followed, even one that stays in the collection: each
	// directory of the path is one, and the file is a regular file. A link
	// to a directory would otherwise serve what git keeps under another
	// name.
	var info fs.FileInfo

	for end := 0; end < len(name); {
		next := strings.IndexByte(name[end:], '/')
		if next < 0 {
			end = len(name)
		} else {
			end += next
		}

		info, err = dir.Lstat(filepath.FromSlash(name[:end]))
		if err != nil || (end < len(name) && !info.IsDir()) {
			return nil, ErrCollectionNotFound
		}

		end++
	}

	if !info.Mode().IsRegular() {
		return nil, ErrCollectionNotFound
	}

	if info.Size() > MaxCollectionFileBytes {
		return nil, ErrCollectionTooLarge
	}

	file, err := dir.Open(local)
	if err != nil {
		return nil, ErrCollectionNotFound
	}

	defer func() { _ = file.Close() }()

	data, err := io.ReadAll(io.LimitReader(file, MaxCollectionFileBytes+1))
	if err != nil {
		return nil, err
	}

	if len(data) > MaxCollectionFileBytes {
		return nil, ErrCollectionTooLarge
	}

	return data, nil
}
