// Package gdrive reads and writes a folder of Google Drive through the Drive
// API.
//
// Drive finds a file by its identifier and lets two of them share a name. The
// Reader turns the tree into paths, and tells the files of a same path apart.
// The Connector, for the workspaces, takes the oldest.
package gdrive

import (
	"cmp"
	"context"
	"io"
	"maps"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/bornholm/lightness/internal/adapter/storage"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
	"golang.org/x/sync/errgroup"
)

// Kind is the name of the connector.
const Kind = "google-drive"

// FolderField is the setting that names the folder to read.
const FolderField = "folder"

const (
	// pageSize is the largest page Drive gives.
	pageSize = 1000
	// folderBatch is how many folders one listing covers, and scanRequests how
	// many listings run at once.
	folderBatch  = 40
	scanRequests = 4
	// maxListBytes bounds one page of a listing.
	maxListBytes = 16 << 20
)

// exports are the native documents of Google the reader gives, and the format
// it asks for.
var exports = map[string]struct{ mime, extension string }{
	"application/vnd.google-apps.document":     {"application/vnd.openxmlformats-officedocument.wordprocessingml.document", ".docx"},
	"application/vnd.google-apps.spreadsheet":  {"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", ".xlsx"},
	"application/vnd.google-apps.presentation": {"application/pdf", ".pdf"},
}

const (
	nativePrefix = "application/vnd.google-apps."
	folderType   = nativePrefix + "folder"
)

// Reader implements port.Reader and port.Walker on a folder of Drive.
type Reader struct {
	client
	folder string

	mu sync.Mutex
	// files are the files of the listings, by key.
	files map[string]file
}

var (
	_ port.Reader = (*Reader)(nil)
	_ port.Walker = (*Reader)(nil)
)

// file is a file or a folder, as Drive describes it.
type file struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Parents      []string `json:"parents"`
	MimeType     string   `json:"mimeType"`
	Size         string   `json:"size"`
	MD5          string   `json:"md5Checksum"`
	CreatedTime  string   `json:"createdTime"`
	ModifiedTime string   `json:"modifiedTime"`
	Trashed      bool     `json:"trashed"`
}

const fileFields = "id,name,parents,mimeType,size,md5Checksum,createdTime,modifiedTime,trashed"

// info describes the file under a key. A native document has no checksum: its
// date changes with it.
func (f file) info(key string) port.ObjectInfo {
	size, _ := strconv.ParseInt(f.Size, 10, 64)

	return port.ObjectInfo{Key: key, Size: size, Tag: cmp.Or(f.MD5, f.ModifiedTime)}
}

var folderID = regexp.MustCompile(`^[A-Za-z0-9_-]{10,200}$`)

// ParseFolder reads the folder a user gave: its link, its identifier, or
// nothing for the whole Drive.
func ParseFolder(text string) (string, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return "root", nil
	}

	if parsed, err := url.Parse(text); err == nil && parsed.Host != "" {
		if !strings.EqualFold(parsed.Hostname(), "drive.google.com") {
			return "", errors.Wrap(port.ErrInvalid, "not a link of Google Drive")
		}

		text = parsed.Query().Get("id")
		segments := strings.Split(parsed.Path, "/")
		if i := slices.Index(segments, "folders"); i >= 0 && i+1 < len(segments) {
			text = segments[i+1]
		}
	}

	if !folderID.MatchString(text) {
		return "", errors.Wrap(port.ErrInvalid, "not a folder of Google Drive")
	}

	return text, nil
}

// New returns a reader of the folder a user gave. It sends nothing.
func New(account Account, folder string) (*Reader, error) {
	id, err := ParseFolder(folder)
	if err != nil {
		return nil, err
	}

	return &Reader{client: newClient(account), folder: id, files: map[string]file{}}, nil
}

// children returns what some folders hold themselves.
func (c *client) children(ctx context.Context, folders []string) ([]file, error) {
	clauses := make([]string, len(folders))
	for i, id := range folders {
		// Google gave these identifiers, or ParseFolder checked them.
		clauses[i] = "'" + id + "' in parents"
	}

	query := url.Values{
		"q":                         {"(" + strings.Join(clauses, " or ") + ") and trashed = false"},
		"fields":                    {"nextPageToken,incompleteSearch,files(" + fileFields + ")"},
		"pageSize":                  {strconv.Itoa(pageSize)},
		"includeItemsFromAllDrives": {"true"},
	}

	var found []file
	for {
		var page struct {
			Files            []file `json:"files"`
			NextPageToken    string `json:"nextPageToken"`
			IncompleteSearch bool   `json:"incompleteSearch"`
		}
		if err := c.decode(ctx, "a listing", "/files", query, &page); err != nil {
			return nil, err
		}
		// A file left out would look deleted.
		if page.IncompleteSearch {
			return nil, errors.New("google drive: the listing is incomplete")
		}

		found = append(found, page.Files...)
		if page.NextPageToken == "" {
			return found, nil
		}
		if page.NextPageToken == query.Get("pageToken") {
			return nil, errors.New("google drive: the listing does not end")
		}
		query.Set("pageToken", page.NextPageToken)
	}
}

// segment turns a name into a segment of a key.
func segment(name string) string {
	name = strings.Map(func(c rune) rune {
		if c == '/' || c == '\\' || c < 0x20 || c == 0x7f {
			return '_'
		}

		return c
	}, strings.ToValidUTF8(name, "_"))

	if name == "" || name == "." || name == ".." {
		return "_"
	}

	return name
}

// given returns the name the reader gives to a file, or false for one it does
// not give: a shortcut, a form.
func given(f file) (string, bool) {
	name := segment(f.Name)

	if export, ok := exports[f.MimeType]; ok {
		if !strings.EqualFold(path.Ext(name), export.extension) {
			name += export.extension
		}

		return name, true
	}

	return name, !strings.HasPrefix(f.MimeType, nativePrefix)
}

// apart tells a file from another of the same path. The identifier does not
// change, so neither does the key.
func apart(key, id string) string {
	extension := path.Ext(key)

	return strings.TrimSuffix(key, extension) + " (" + id[max(0, len(id)-8):] + ")" + extension
}

// byAge sorts files from the oldest.
func byAge(a, b file) int {
	return cmp.Or(cmp.Compare(a.CreatedTime, b.CreatedTime), cmp.Compare(a.ID, b.ID))
}

// located is a file and the path of its folder.
type located struct {
	file
	dir string
}

// name gives each file its key.
func name(files []located) map[string]file {
	// The oldest file keeps its name when another takes the same.
	slices.SortFunc(files, func(a, b located) int { return byAge(a.file, b.file) })

	keys := make(map[string]file, len(files))
	for _, f := range files {
		name, ok := given(f.file)
		if !ok {
			continue
		}

		key := f.dir + name
		if _, taken := keys[key]; taken {
			key = apart(key, f.ID)
		}
		if storage.CheckKey(key) == nil {
			keys[key] = f.file
		}
	}

	return keys
}

// Scan implements port.Reader.
func (r *Reader) Scan(ctx context.Context, prefix string) ([]port.ObjectInfo, error) {
	if err := storage.CheckScanPrefix(prefix); err != nil {
		return nil, err
	}

	objects, err := r.Walk(ctx, func(dir string) bool {
		return strings.HasPrefix(dir+"/", prefix) || strings.HasPrefix(prefix, dir+"/")
	})

	return slices.DeleteFunc(objects, func(o port.ObjectInfo) bool { return !strings.HasPrefix(o.Key, prefix) }), err
}

// root returns the folder a location names. The listing of a folder that does
// not exist is empty: this one fails. It also gives the identifier of "root",
// which the files name.
func (c *client) root(ctx context.Context, id string) (file, error) {
	var root file
	if err := c.decode(ctx, "the folder", "/files/"+id, url.Values{"fields": {fileFields}}, &root); err != nil {
		return file{}, err
	}

	switch {
	case root.ID == "":
		return file{}, errors.New("google drive: unreadable answer on the folder")
	case root.Trashed:
		return file{}, errors.Wrap(port.ErrNotFound, "google drive: the folder is in the trash")
	case root.MimeType != folderType:
		return file{}, errors.Wrap(port.ErrInvalid, "google drive: this is not a folder")
	}

	return root, nil
}

// tree is what a folder of Drive holds.
type tree struct {
	files []located
	// folders gives the path of each folder seen, ending with a slash.
	folders map[string]string
}

// walk lists a folder whose path is base. With strict, only the names a key
// gives back as they are count, and one folder for each path, the oldest: the
// one a lookup finds. The tree comes with an error when the time ran out.
func (c *client) walk(ctx context.Context, id, base string, strict bool, enter func(dir string) bool) (tree, error) {
	out := tree{folders: map[string]string{id: base}}
	taken := map[string]bool{}
	level := []string{id}

	for len(level) > 0 {
		batches := slices.Collect(slices.Chunk(level, folderBatch))
		found := make([][]file, len(batches))

		group, groupCtx := errgroup.WithContext(ctx)
		group.SetLimit(scanRequests)
		for i, batch := range batches {
			group.Go(func() error {
				var err error
				found[i], err = c.children(groupCtx, batch)

				return err
			})
		}
		failure := group.Wait()

		level = nil
		children := slices.Concat(found...)
		slices.SortFunc(children, byAge)
		for _, f := range children {
			if f.ID == "" || f.Trashed || len(f.Parents) == 0 || strict && segment(f.Name) != f.Name {
				continue
			}
			dir, ok := out.folders[f.Parents[0]]
			if !ok {
				continue
			}

			if f.MimeType != folderType {
				out.files = append(out.files, located{file: f, dir: dir})

				continue
			}
			sub := dir + segment(f.Name)
			if _, again := out.folders[f.ID]; again || strict && taken[sub] {
				continue
			}
			taken[sub] = true
			out.folders[f.ID] = sub + "/"
			if enter(sub) {
				level = append(level, f.ID)
			}
		}

		if failure != nil {
			return out, failure
		}
	}

	return out, nil
}

// Walk implements port.Walker.
func (r *Reader) Walk(ctx context.Context, enter func(dir string) bool) ([]port.ObjectInfo, error) {
	root, err := r.root(ctx, r.folder)
	if err != nil {
		return nil, err
	}

	// Out of time, what was seen is enough for a check.
	tree, failure := r.walk(ctx, root.ID, "", false, enter)
	if failure != nil && !errors.Is(failure, context.DeadlineExceeded) {
		return nil, failure
	}

	keys := name(tree.files)

	r.mu.Lock()
	maps.Copy(r.files, keys)
	r.mu.Unlock()

	return infos(keys), failure
}

// infos describes files by key, sorted.
func infos(keys map[string]file) []port.ObjectInfo {
	objects := make([]port.ObjectInfo, 0, len(keys))
	for key, f := range keys {
		objects = append(objects, f.info(key))
	}
	slices.SortFunc(objects, func(a, b port.ObjectInfo) int { return cmp.Compare(a.Key, b.Key) })

	return objects
}

func (r *Reader) find(key string) (file, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	f, ok := r.files[key]

	return f, ok
}

// Read implements port.Reader. It returns port.ErrFileRefused for a document
// too large to export, or whose owner forbids the download.
func (r *Reader) Read(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := storage.CheckKey(key); err != nil {
		return nil, err
	}

	f, ok := r.find(key)
	if !ok {
		// Nothing gives an identifier from a path but the listing of its
		// folder.
		if _, err := r.Scan(ctx, dirOf(key)); err != nil {
			return nil, err
		}
		if f, ok = r.find(key); !ok {
			return nil, errors.WithStack(port.ErrNotFound)
		}
	}

	target, query := "/files/"+url.PathEscape(f.ID), url.Values{}
	if export, native := exports[f.MimeType]; native {
		target += "/export"
		query.Set("mimeType", export.mime)
	} else {
		query.Set("alt", "media")
	}

	res, err := r.get(ctx, "a file", target, query)
	if err != nil {
		return nil, err
	}

	return res.Body, nil
}

// dirOf returns the folder of a key as a prefix, empty for the root.
func dirOf(key string) string {
	if i := strings.LastIndexByte(key, '/'); i >= 0 {
		return key[:i+1]
	}

	return ""
}
