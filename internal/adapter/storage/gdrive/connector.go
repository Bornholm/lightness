package gdrive

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bornholm/lightness/internal/adapter/storage"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

// DefaultFolder is the folder of the workspaces when the user names none.
const DefaultFolder = "lightness"

const (
	// settle is how long the listings of Drive may miss a write: nothing
	// says they follow at once. Meanwhile the connector trusts what Drive
	// answered to the write.
	settle = 2 * time.Minute
	// folderLife is how long the identifier of a folder is reused.
	folderLife = 5 * time.Minute
	// maxKnown bounds what is remembered of one location.
	maxKnown = 20000
	// memoLife is how long a location nobody opens is remembered. It is longer
	// than any write to it.
	memoLife = time.Hour
)

// Connector implements port.Connector on a folder of Drive.
//
// A final key that exists keeps its file: the content is updated in place, so
// the shares and the history the user sees in Drive stay. What is removed goes
// to the trash of Drive.
type Connector struct {
	client
	root string
	memo *memo
}

var _ port.Connector = (*Connector)(nil)

// memo is what is known of a location, across the connectors opened on it.
type memo struct {
	// making keeps two writes from creating the same folder twice.
	making sync.Mutex

	mu      sync.Mutex
	folders map[string]remembered
	files   map[string]remembered
	// gone are the files removed a moment ago, which a listing may still
	// hold.
	gone map[string]time.Time
	ids  []string

	// opened belongs to memos.
	opened time.Time
}

// memos keeps what is known of each location, for the connectors opened on it.
type memos struct {
	mu  sync.Mutex
	all map[string]*memo
}

// of returns what is known of a location, and forgets the ones nobody opened
// for memoLife.
func (m *memos) of(ownerID, root string, now time.Time) *memo {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.all == nil {
		m.all = map[string]*memo{}
	}
	maps.DeleteFunc(m.all, func(_ string, known *memo) bool { return now.Sub(known.opened) > memoLife })

	key := ownerID + "\x00" + root
	if m.all[key] == nil {
		m.all[key] = newMemo()
	}
	m.all[key].opened = now

	return m.all[key]
}

type remembered struct {
	file  file
	until time.Time
	// written is set for a file this server wrote.
	written bool
}

func newMemo() *memo {
	return &memo{folders: map[string]remembered{}, files: map[string]remembered{}, gone: map[string]time.Time{}}
}

func (m *memo) folder(dir string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	known, ok := m.folders[dir]
	if !ok || time.Now().After(known.until) {
		return "", false
	}

	return known.file.ID, true
}

func (m *memo) keepFolder(dir, id string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if len(m.folders) >= maxKnown {
		clear(m.folders)
	}
	m.folders[dir] = remembered{file: file{ID: id}, until: time.Now().Add(folderLife)}
}

func (m *memo) known(key string) (remembered, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	known, ok := m.files[key]

	return known, ok && time.Now().Before(known.until)
}

func (m *memo) keep(key string, f file, written bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now()
	if len(m.files) >= maxKnown {
		maps.DeleteFunc(m.files, func(_ string, r remembered) bool { return !r.written || now.After(r.until) })
	}
	m.files[key] = remembered{file: f, until: now.Add(settle), written: written}
}

func (m *memo) forget(key string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	delete(m.files, key)
}

func (m *memo) bury(ids ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now()
	maps.DeleteFunc(m.gone, func(_ string, until time.Time) bool { return now.After(until) })
	for _, id := range ids {
		m.gone[id] = now.Add(settle)
	}
}

func (m *memo) buried(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	return time.Now().Before(m.gone[id])
}

// drop forgets everything under a prefix, empty for all.
func (m *memo) drop(prefix string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	maps.DeleteFunc(m.folders, func(dir string, _ remembered) bool { return strings.HasPrefix(dir, prefix) })
	maps.DeleteFunc(m.files, func(key string, _ remembered) bool { return strings.HasPrefix(key, prefix) })
	if prefix == "" {
		m.ids = nil
	}
}

// recent returns the files this server wrote under a prefix a moment ago.
func (m *memo) recent(prefix string) map[string]file {
	m.mu.Lock()
	defer m.mu.Unlock()

	found := map[string]file{}
	for key, known := range m.files {
		if known.written && strings.HasPrefix(key, prefix) && time.Now().Before(known.until) {
			found[key] = known.file
		}
	}

	return found
}

// Definition describes the connector. Open gives the account of a user, and
// Check refuses one that did not let lightness write.
func Definition(open func(ownerID string) Account, check func(ctx context.Context, ownerID string) error) storage.AccountKind {
	var shared memos

	return storage.AccountKind{
		Name:          Kind,
		Fields:        []storage.Field{{Key: FolderField, Label: "Lien du dossier à lire, ou vide pour tout le Drive"}},
		StorageFields: []storage.Field{{Key: FolderField, Label: "Lien du dossier des workspaces"}},
		OpenReader: func(config map[string]string, ownerID string) (port.Reader, error) {
			return New(open(ownerID), config[FolderField])
		},
		Open: func(ctx context.Context, config map[string]string, ownerID string) (port.Connector, error) {
			if err := check(ctx, ownerID); err != nil {
				return nil, err
			}

			// The folder is named since the location was saved: without it,
			// another account would look like an empty location.
			if config[FolderField] == "" {
				return nil, errors.Wrap(port.ErrInvalid, "the location names no folder of Google Drive")
			}
			root, err := ParseFolder(config[FolderField])
			if err != nil {
				return nil, err
			}

			return newConnector(open(ownerID), root, shared.of(ownerID, root, time.Now())), nil
		},
		Prepare: func(ctx context.Context, config map[string]string, ownerID string) (map[string]string, error) {
			if err := check(ctx, ownerID); err != nil {
				return nil, err
			}

			id, err := PrepareFolder(ctx, open(ownerID), config[FolderField])
			if err != nil {
				return nil, err
			}

			prepared := maps.Clone(config)
			prepared[FolderField] = id

			return prepared, nil
		},
	}
}

func newConnector(account Account, root string, memo *memo) *Connector {
	return &Connector{client: newClient(account), root: root, memo: memo}
}

// NewConnector returns a connector on a folder, by its identifier.
func NewConnector(account Account, root string) *Connector {
	return newConnector(account, root, newMemo())
}

// PrepareFolder returns the identifier of the folder a user gave for their
// workspaces. Without one, it finds or creates DefaultFolder in their Drive.
func PrepareFolder(ctx context.Context, account Account, text string) (string, error) {
	if strings.TrimSpace(text) == "" {
		c := NewConnector(account, "root")

		return c.makeFolder(ctx, DefaultFolder+"/")
	}

	id, err := ParseFolder(text)
	if err != nil {
		return "", err
	}

	c := newClient(account)
	root, err := c.root(ctx, id)

	return root.ID, err
}

// errStale means that a folder is no longer where it was: what is known of the
// location is dropped, and the operation starts again, once.
var errStale = errors.New("google drive: a folder went away")

func (c *Connector) again(do func() error) error {
	err := do()
	if !errors.Is(err, errStale) {
		return err
	}

	c.memo.drop("")
	if err = do(); errors.Is(err, errStale) {
		return errors.Wrap(port.ErrNotFound, "google drive: the folder of the location")
	}

	return err
}

func quote(name string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(name) + "'"
}

// named returns what a folder holds under a name, the oldest first.
func (c *Connector) named(ctx context.Context, parent, name string) (files, folders []file, err error) {
	query := url.Values{
		"q":                         {quote(parent) + " in parents and name = " + quote(name) + " and trashed = false"},
		"fields":                    {"nextPageToken,files(" + fileFields + ")"},
		"pageSize":                  {"100"},
		"includeItemsFromAllDrives": {"true"},
	}

	// Drive may cut any answer. A file left out would be made a second time.
	var all []file
	for {
		var page struct {
			Next  string `json:"nextPageToken"`
			Files []file `json:"files"`
		}
		err = c.decode(ctx, "a lookup", "/files", query, &page)
		if errors.Is(err, port.ErrNotFound) {
			return nil, nil, errors.WithStack(errStale)
		}
		if err != nil {
			return nil, nil, err
		}

		all = append(all, page.Files...)
		if page.Next == "" {
			break
		}
		if page.Next == query.Get("pageToken") {
			return nil, nil, errors.New("google drive: the lookup does not end")
		}
		query.Set("pageToken", page.Next)
	}

	slices.SortFunc(all, byAge)
	for _, f := range all {
		switch {
		case f.Name != name || f.Trashed || c.memo.buried(f.ID):
		case f.MimeType == folderType:
			folders = append(folders, f)
		case !strings.HasPrefix(f.MimeType, nativePrefix):
			files = append(files, f)
		}
	}

	return files, folders, nil
}

// folder returns the identifier of the folder of a prefix, empty for the root
// of the location, or port.ErrNotFound.
func (c *Connector) folder(ctx context.Context, dir string) (string, error) {
	if dir == "" {
		return c.root, nil
	}
	if id, ok := c.memo.folder(dir); ok {
		return id, nil
	}

	parent, err := c.folder(ctx, dirOf(strings.TrimSuffix(dir, "/")))
	if err != nil {
		return "", err
	}

	_, folders, err := c.named(ctx, parent, path.Base(dir))
	if err != nil {
		return "", err
	}
	if len(folders) == 0 {
		return "", errors.WithStack(port.ErrNotFound)
	}
	c.memo.keepFolder(dir, folders[0].ID)

	return folders[0].ID, nil
}

// makeFolder returns the folder of a prefix, created with those above it when
// it is missing.
func (c *Connector) makeFolder(ctx context.Context, dir string) (string, error) {
	if id, err := c.folder(ctx, dir); !errors.Is(err, port.ErrNotFound) {
		return id, err
	}

	c.memo.making.Lock()
	defer c.memo.making.Unlock()

	return c.makeMissing(ctx, dir)
}

func (c *Connector) makeMissing(ctx context.Context, dir string) (string, error) {
	// Another write may have made it.
	if id, err := c.folder(ctx, dir); !errors.Is(err, port.ErrNotFound) {
		return id, err
	}

	parent, err := c.makeMissing(ctx, dirOf(strings.TrimSuffix(dir, "/")))
	if err != nil {
		return "", err
	}

	made, err := c.create(ctx, parent, path.Base(dir), folderType, nil)
	if err != nil {
		return "", err
	}
	c.memo.keepFolder(dir, made.ID)

	return made.ID, nil
}

// lookup finds the file of a key, or returns port.ErrNotFound. Folder tells
// that a folder has this name.
func (c *Connector) lookup(ctx context.Context, key string) (files []file, folder bool, err error) {
	parent, err := c.folder(ctx, dirOf(key))
	if err != nil {
		return nil, false, err
	}

	files, folders, err := c.named(ctx, parent, path.Base(key))
	if err != nil {
		return nil, false, err
	}
	if len(files) == 0 {
		return nil, len(folders) > 0, errors.WithStack(port.ErrNotFound)
	}

	return files, len(folders) > 0, nil
}

// current returns the file of a key as Drive has it now. What this server
// wrote a moment ago is asked by its identifier, which a listing may not know
// yet. Folder tells that no file but a folder has this name.
func (c *Connector) current(ctx context.Context, key string) (found file, folder bool, err error) {
	if known, ok := c.memo.known(key); ok && known.written {
		f, err := c.byID(ctx, known.file.ID)
		if err == nil && f.Name == path.Base(key) && slices.Equal(f.Parents, known.file.Parents) {
			return f, false, nil
		}
		if err != nil && !errors.Is(err, port.ErrNotFound) {
			return file{}, false, err
		}
		c.memo.forget(key)
	}

	files, folder, err := c.lookup(ctx, key)
	if err != nil {
		return file{}, folder, err
	}

	return files[0], false, nil
}

// byID returns a file that is not in the trash, or port.ErrNotFound.
func (c *Connector) byID(ctx context.Context, id string) (file, error) {
	var f file
	if err := c.decode(ctx, "a file", "/files/"+url.PathEscape(id), url.Values{"fields": {fileFields}}, &f); err != nil {
		return file{}, err
	}
	if f.ID == "" || f.Trashed {
		return file{}, errors.WithStack(port.ErrNotFound)
	}

	return f, nil
}

func (c *Connector) Read(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := storage.CheckKey(key); err != nil {
		return nil, err
	}

	if known, ok := c.memo.known(key); ok {
		content, err := c.download(ctx, known.file.ID)
		if !errors.Is(err, port.ErrNotFound) {
			return content, err
		}
		c.memo.forget(key)
	}

	var content io.ReadCloser
	err := c.again(func() error {
		files, _, err := c.lookup(ctx, key)
		if err != nil {
			return err
		}
		content, err = c.download(ctx, files[0].ID)

		return err
	})

	return content, err
}

func (c *Connector) download(ctx context.Context, id string) (io.ReadCloser, error) {
	res, err := c.get(ctx, "a file", "/files/"+url.PathEscape(id), url.Values{"alt": {"media"}})
	if err != nil {
		return nil, err
	}

	return res.Body, nil
}

func (c *Connector) Stat(ctx context.Context, key string) (int64, error) {
	if err := storage.CheckKey(key); err != nil {
		return 0, err
	}

	var found file
	err := c.again(func() (err error) {
		found, _, err = c.current(ctx, key)

		return err
	})
	if err != nil {
		return 0, err
	}

	return found.info(key).Size, nil
}

func (c *Connector) WriteProvisional(ctx context.Context, key string, content io.Reader) error {
	if err := storage.CheckKey(key); err != nil {
		return err
	}

	body, err := spool(content)
	if err != nil {
		return err
	}
	defer body.Close()

	return c.again(func() error { return c.put(ctx, key, body, "application/octet-stream") })
}

// put stores a content under a key: in the file that is there, or a new one.
func (c *Connector) put(ctx context.Context, key string, body *content, mimeType string) error {
	existing, _, err := c.current(ctx, key)
	if err == nil {
		updated, err := c.update(ctx, existing, body)
		if err != nil {
			return err
		}
		c.memo.keep(key, updated, true)

		return nil
	}
	if !errors.Is(err, port.ErrNotFound) {
		return err
	}

	parent, err := c.makeFolder(ctx, dirOf(key))
	if err != nil {
		return err
	}
	created, err := c.create(ctx, parent, path.Base(key), mimeType, body)
	if err != nil {
		return err
	}
	c.memo.keep(key, created, true)

	return nil
}

func (c *Connector) Commit(ctx context.Context, provisionalKey, key string) error {
	for _, k := range []string{provisionalKey, key} {
		if err := storage.CheckKey(k); err != nil {
			return err
		}
	}

	return c.again(func() error { return c.commit(ctx, provisionalKey, key) })
}

func (c *Connector) commit(ctx context.Context, provisionalKey, key string) error {
	source, _, err := c.current(ctx, provisionalKey)
	if errors.Is(err, port.ErrNotFound) {
		// Already committed by an earlier, interrupted attempt?
		_, _, err := c.current(ctx, key)

		return err
	}
	if err != nil {
		return err
	}

	target, folder, err := c.current(ctx, key)
	switch {
	case err == nil:
		if target.MD5 == "" || target.MD5 != source.MD5 || target.Size != source.Size {
			if target, err = c.replace(ctx, source, target); err != nil {
				return err
			}
		}
		c.memo.keep(key, target, true)

		return c.discard(ctx, provisionalKey, source)
	case !errors.Is(err, port.ErrNotFound):
		return err
	case folder:
		// A file never takes the place of a folder.
		return errors.Wrapf(port.ErrConflict, "a folder is at %q", key)
	}

	parent, err := c.makeFolder(ctx, dirOf(key))
	if err != nil {
		return err
	}

	// Drive does not change the type of a file it has: one a person will open
	// is made again with its own.
	if wanted := typeOf(key); wanted != "" && wanted != source.MimeType {
		created, err := c.copyAs(ctx, source, parent, path.Base(key), wanted)
		if err != nil {
			return err
		}
		c.memo.keep(key, created, true)

		return c.discard(ctx, provisionalKey, source)
	}

	query := url.Values{"fields": {fileFields}}
	if !slices.Contains(source.Parents, parent) {
		query.Set("addParents", parent)
		query.Set("removeParents", strings.Join(source.Parents, ","))
	}
	moved, err := c.patch(ctx, source.ID, query, map[string]any{"name": path.Base(key)})
	if err != nil {
		return err
	}
	c.memo.forget(provisionalKey)
	if moved.Trashed {
		return errors.WithStack(errStale)
	}
	c.memo.keep(key, moved, true)

	return nil
}

func (c *Connector) fetch(ctx context.Context, f file) (*content, error) {
	reader, err := c.download(ctx, f.ID)
	if err != nil {
		return nil, err
	}
	defer reader.Close()

	return spool(reader)
}

func (c *Connector) replace(ctx context.Context, source, target file) (file, error) {
	body, err := c.fetch(ctx, source)
	if err != nil {
		return file{}, err
	}
	defer body.Close()

	return c.update(ctx, target, body)
}

func (c *Connector) copyAs(ctx context.Context, source file, parent, name, mimeType string) (file, error) {
	body, err := c.fetch(ctx, source)
	if err != nil {
		return file{}, err
	}
	defer body.Close()

	return c.create(ctx, parent, name, mimeType, body)
}

// discard removes a provisional file whose content is in place. It is not one
// of the user, so the trash does not keep it, unless Drive only allows that.
func (c *Connector) discard(ctx context.Context, key string, f file) error {
	c.memo.forget(key)
	c.memo.bury(f.ID)

	res, err := c.send(ctx, request{what: "a removal", method: http.MethodDelete, target: c.account.URL + "/files/" + url.PathEscape(f.ID), query: url.Values{}})
	if err == nil {
		return errors.WithStack(res.Body.Close())
	}
	if errors.Is(err, port.ErrNotFound) {
		return nil
	}

	return c.trash(ctx, f.ID)
}

func (c *Connector) trash(ctx context.Context, id string) error {
	_, err := c.patch(ctx, id, url.Values{"fields": {fileFields}}, map[string]any{"trashed": true})
	if err != nil && !errors.Is(err, port.ErrNotFound) {
		return err
	}
	c.memo.bury(id)

	return nil
}

func (c *Connector) patch(ctx context.Context, id string, query url.Values, body map[string]any) (file, error) {
	var out file
	res, err := c.send(ctx, request{
		what: "a change", method: http.MethodPatch, target: c.account.URL + "/files/" + url.PathEscape(id), query: query,
		header: map[string]string{"Content-Type": "application/json; charset=UTF-8"}, body: jsonBody(body),
	})
	if err != nil {
		return out, err
	}

	return out, decodeBody(ctx, "a change", res, &out)
}

func (c *Connector) Delete(ctx context.Context, key string) error {
	if err := storage.CheckKey(key); err != nil {
		return err
	}

	return c.again(func() error {
		// Every file of this name goes: another would come back in its place.
		ids := map[string]bool{}
		if f, _, err := c.current(ctx, key); err == nil {
			ids[f.ID] = true
		} else if !errors.Is(err, port.ErrNotFound) {
			return err
		}

		files, _, err := c.lookup(ctx, key)
		if err != nil && !errors.Is(err, port.ErrNotFound) {
			return err
		}
		for _, f := range files {
			ids[f.ID] = true
		}

		c.memo.forget(key)
		for id := range ids {
			if err := c.trash(ctx, id); err != nil {
				return err
			}
		}

		return nil
	})
}

func (c *Connector) DeletePrefix(ctx context.Context, prefix string) error {
	if err := storage.CheckPrefix(prefix); err != nil {
		return err
	}

	return c.again(func() error {
		dir := strings.TrimSuffix(prefix, "/")

		parent, err := c.folder(ctx, dirOf(dir))
		if errors.Is(err, port.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}

		_, folders, err := c.named(ctx, parent, path.Base(dir))
		if err != nil {
			return err
		}
		ids := map[string]bool{}
		for _, f := range folders {
			ids[f.ID] = true
		}
		// One made a moment ago may be missing from the listing.
		if id, ok := c.memo.folder(prefix); ok {
			ids[id] = true
		}

		for _, f := range c.memo.recent(prefix) {
			c.memo.bury(f.ID)
		}
		c.memo.drop(prefix)
		for id := range ids {
			if err := c.trash(ctx, id); err != nil {
				return err
			}
		}

		return nil
	})
}

func (c *Connector) List(ctx context.Context, prefix string) ([]string, error) {
	objects, err := c.Scan(ctx, prefix)
	if err != nil {
		return nil, err
	}

	keys := make([]string, 0, len(objects))
	for _, object := range objects {
		keys = append(keys, object.Key)
	}

	return keys, nil
}

func (c *Connector) Scan(ctx context.Context, prefix string) ([]port.ObjectInfo, error) {
	if err := storage.CheckScanPrefix(prefix); err != nil {
		return nil, err
	}

	// A workspace takes a missing file for a removed one. The folder of the
	// location is checked each time: gone, or of another account, it fails
	// instead of looking empty.
	root, err := c.client.root(ctx, c.root)
	if err != nil {
		return nil, err
	}

	var (
		keys map[string]file
		// away is set when the folder of the prefix is what went away. For
		// any other, an empty answer would be wrong.
		away bool
	)
	err = c.again(func() error {
		away = false
		id, err := root.ID, error(nil)
		if prefix != "" {
			id, err = c.folder(ctx, prefix)
		}
		if errors.Is(err, port.ErrNotFound) {
			keys = map[string]file{}

			return nil
		}
		if err != nil {
			return err
		}

		// A folder in the trash lists nothing. The one that is known may be
		// there, or be moved.
		if prefix != "" {
			switch f, err := c.byID(ctx, id); {
			case errors.Is(err, port.ErrNotFound), err == nil && f.Name != path.Base(prefix):
				away = true

				return errors.WithStack(errStale)
			case err != nil:
				return err
			}
		}

		found, err := c.walk(ctx, id, prefix, true, func(string) bool { return true })
		if errors.Is(err, port.ErrNotFound) {
			return errors.WithStack(errStale)
		}
		if err != nil {
			return err
		}
		keys, err = c.settled(ctx, prefix, found)

		return err
	})
	if away && errors.Is(err, port.ErrNotFound) {
		// Moved or removed under our eyes: there is nothing there now.
		return []port.ObjectInfo{}, nil
	}
	if err != nil {
		return nil, err
	}

	return infos(keys), nil
}

// settled turns a listing into keys, once compared with what this server wrote
// and removed a moment ago, which the listing may not show yet.
func (c *Connector) settled(ctx context.Context, prefix string, found tree) (map[string]file, error) {
	for id, dir := range found.folders {
		if dir != "" {
			c.memo.keepFolder(dir, id)
		}
	}

	recent := c.memo.recent(prefix)
	written := map[string]file{}
	for _, f := range recent {
		written[f.ID] = f
	}

	keys := map[string]file{}
	add := func(dir string, f file) {
		key := dir + f.Name
		if _, taken := keys[key]; !taken && !strings.HasPrefix(f.MimeType, nativePrefix) && storage.CheckKey(key) == nil {
			keys[key] = f
		}
	}

	// The files come from the oldest.
	for _, f := range found.files {
		w, ours := written[f.ID]
		if c.memo.buried(f.ID) || ours && (w.Name != f.Name || !slices.Equal(w.Parents, f.Parents) || w.MD5 != f.MD5) {
			continue
		}
		delete(written, f.ID)
		add(f.dir, f.file)
	}

	// What is left differs from the listing: Drive says which is right.
	for key, f := range recent {
		if _, open := written[f.ID]; !open {
			continue
		}

		now, err := c.byID(ctx, f.ID)
		if errors.Is(err, port.ErrNotFound) {
			c.memo.forget(key)

			continue
		}
		if err != nil {
			return nil, err
		}

		dir, ok := dirOf(key), slices.Equal(now.Parents, f.Parents)
		if !ok && len(now.Parents) > 0 {
			dir, ok = found.folders[now.Parents[0]]
		}
		if !ok || now.Name != path.Base(key) {
			c.memo.forget(key)
		}
		if ok {
			add(dir, now)
		}
	}

	for key, f := range keys {
		if _, ok := recent[key]; !ok {
			c.memo.keep(key, f, false)
		}
	}

	return keys, nil
}

// content is something to send, that can be read again from its start.
type content struct {
	data []byte
}

// spool keeps a content for the retries. The limits of the workspaces bound
// it.
func spool(from io.Reader) (*content, error) {
	data, err := io.ReadAll(from)

	return &content{data: data}, errors.WithStack(err)
}

func (b *content) Close() { b.data = nil }

func (b *content) open() (io.Reader, int64, error) {
	return bytes.NewReader(b.data), int64(len(b.data)), nil
}

// maxMultipart is the largest content Drive takes with its description.
const maxMultipart = 5_000_000

// create makes a file, or a folder without a content. Its identifier is chosen
// first: a request sent again after an error makes no second one.
func (c *Connector) create(ctx context.Context, parent, name, mimeType string, body *content) (file, error) {
	id, err := c.newID(ctx)
	if err != nil {
		return file{}, err
	}

	meta := map[string]any{"id": id, "name": name, "mimeType": mimeType, "parents": []string{parent}}

	var made file
	if body == nil {
		res, err := c.send(ctx, request{
			what: "a new folder", method: http.MethodPost, target: c.account.URL + "/files", query: url.Values{"fields": {fileFields}},
			header: map[string]string{"Content-Type": "application/json; charset=UTF-8"}, body: jsonBody(meta),
		})
		if err == nil {
			err = decodeBody(ctx, "a new folder", res, &made)
		}
		made, err = c.made(ctx, id, made, err)
		if err != nil {
			return file{}, err
		}
	} else {
		made, err = c.upload(ctx, http.MethodPost, "/files", meta, mimeType, body)
		if made, err = c.made(ctx, id, made, err); err != nil {
			return file{}, err
		}
	}

	// Its folder is in the trash, and so is the file: nobody would find it.
	if made.Trashed {
		return file{}, errors.WithStack(errStale)
	}

	return made, nil
}

// made reads the answer to a creation: an earlier attempt may have made the
// file, and a folder that went away takes nothing.
func (c *Connector) made(ctx context.Context, id string, made file, err error) (file, error) {
	switch {
	case errors.Is(err, errExists):
		err = c.decode(ctx, "a file", "/files/"+url.PathEscape(id), url.Values{"fields": {fileFields}}, &made)
	case errors.Is(err, port.ErrNotFound):
		err = errors.WithStack(errStale)
	}

	return made, err
}

// update replaces the content of a file.
func (c *Connector) update(ctx context.Context, f file, body *content) (file, error) {
	updated, err := c.upload(ctx, http.MethodPatch, "/files/"+url.PathEscape(f.ID), map[string]any{}, f.MimeType, body)
	if errors.Is(err, port.ErrNotFound) || err == nil && updated.Trashed {
		// Removed since it was found.
		c.memo.bury(f.ID)

		return file{}, errors.WithStack(errStale)
	}

	return updated, err
}

func (c *Connector) upload(ctx context.Context, method, target string, meta map[string]any, mimeType string, body *content) (file, error) {
	var out file

	target = c.account.UploadURL + target
	if len(body.data) <= maxMultipart {
		payload, contentType, err := multipartBody(meta, mimeType, body.data)
		if err != nil {
			return out, err
		}
		res, err := c.send(ctx, request{
			what: "an upload", method: method, target: target, query: url.Values{"uploadType": {"multipart"}, "fields": {fileFields}},
			header: map[string]string{"Content-Type": contentType}, body: (&content{data: payload}).open,
		})
		if err != nil {
			return out, err
		}

		return out, decodeBody(ctx, "an upload", res, &out)
	}

	// Drive does not take a whole content twice at the same address: an upload
	// that was cut starts again from the first request.
	for attempt := 0; ; attempt++ {
		out, err := c.sendLarge(ctx, method, target, meta, mimeType, body)
		if !errors.Is(err, errCut) {
			return out, err
		}
		if attempt >= len(retryDelays) {
			// As for any other request: the run asks Drive for nothing more.
			if errors.Is(err, ErrQuota) {
				c.spent.Store(true)
			}

			return out, err
		}

		select {
		case <-ctx.Done():
			return out, errors.WithStack(ctx.Err())
		case <-time.After(retryDelays[attempt]):
		}
	}
}

func (c *Connector) sendLarge(ctx context.Context, method, target string, meta map[string]any, mimeType string, body *content) (file, error) {
	var out file

	res, err := c.send(ctx, request{
		what: "an upload", method: method, target: target, query: url.Values{"uploadType": {"resumable"}, "fields": {fileFields}},
		header: map[string]string{
			"Content-Type": "application/json; charset=UTF-8", "X-Upload-Content-Type": mimeType,
			"X-Upload-Content-Length": strconv.Itoa(len(body.data)),
		},
		body: jsonBody(meta),
	})
	if err != nil {
		return out, err
	}
	session, err := res.Location()
	res.Body.Close()

	// The token only goes to the server of the API.
	if api, parseErr := url.Parse(c.account.UploadURL); err != nil || parseErr != nil || session.Scheme != api.Scheme || session.Host != api.Host {
		return out, errors.New("google drive: unreadable answer on an upload")
	}

	res, err = c.send(ctx, request{what: "an upload", method: http.MethodPut, target: session.String(), body: body.open, once: true})
	if err != nil {
		return out, err
	}

	return out, decodeBody(ctx, "an upload", res, &out)
}

// newID returns an identifier for a new file.
func (c *Connector) newID(ctx context.Context) (string, error) {
	take := func() string {
		c.memo.mu.Lock()
		defer c.memo.mu.Unlock()

		if len(c.memo.ids) == 0 {
			return ""
		}
		id := c.memo.ids[0]
		c.memo.ids = c.memo.ids[1:]

		return id
	}
	if id := take(); id != "" {
		return id, nil
	}

	var answer struct {
		IDs []string `json:"ids"`
	}
	if err := c.decode(ctx, "new identifiers", "/files/generateIds", url.Values{"count": {"100"}}, &answer); err != nil {
		return "", err
	}

	c.memo.mu.Lock()
	c.memo.ids = append(c.memo.ids, answer.IDs...)
	c.memo.mu.Unlock()

	if id := take(); id != "" {
		return id, nil
	}

	return "", errors.New("google drive: unreadable answer on new identifiers")
}

// multipartBody holds the description of a file and its content.
func multipartBody(meta map[string]any, mimeType string, data []byte) (payload []byte, contentType string, err error) {
	var buffer bytes.Buffer

	encoded, err := json.Marshal(meta)
	if err != nil {
		return nil, "", errors.WithStack(err)
	}

	writer := multipart.NewWriter(&buffer)
	for _, part := range []struct {
		contentType string
		data        []byte
	}{{"application/json; charset=UTF-8", encoded}, {mimeType, data}} {
		w, err := writer.CreatePart(textproto.MIMEHeader{"Content-Type": {part.contentType}})
		if err != nil {
			return nil, "", errors.WithStack(err)
		}
		if _, err := w.Write(part.data); err != nil {
			return nil, "", errors.WithStack(err)
		}
	}
	if err := writer.Close(); err != nil {
		return nil, "", errors.WithStack(err)
	}

	return buffer.Bytes(), "multipart/related; boundary=" + writer.Boundary(), nil
}

// types are those the table of the system may lack. Without its type, Drive
// does not open a file.
var types = map[string]string{
	".md":   "text/markdown",
	".csv":  "text/csv",
	".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	".xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	".pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
	".odt":  "application/vnd.oasis.opendocument.text",
	".ods":  "application/vnd.oasis.opendocument.spreadsheet",
	".odp":  "application/vnd.oasis.opendocument.presentation",
}

// typeOf returns the type of a file from its name, or "".
func typeOf(key string) string {
	extension := strings.ToLower(path.Ext(key))
	if known, ok := types[extension]; ok {
		return known
	}
	known, _, _ := mime.ParseMediaType(mime.TypeByExtension(extension))

	return known
}
