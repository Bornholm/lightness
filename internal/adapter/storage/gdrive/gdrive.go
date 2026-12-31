// Package gdrive reads a folder of Google Drive through the Drive API.
//
// Drive finds a file by its identifier and lets two of them share a name. The
// reader turns the tree into paths, and tells the files of a same path apart.
package gdrive

import (
	"cmp"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bornholm/lightness/internal/adapter/storage"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
	"golang.org/x/sync/errgroup"
)

// Kind is the name of the connector.
const Kind = "google-drive"

// FolderField is the setting that names the folder to read.
const FolderField = "folder"

// DefaultURL is the address of the Drive API.
const DefaultURL = "https://www.googleapis.com/drive/v3"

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

// retryDelays are the waits before a request is made again, when Drive refuses
// it for its rate or fails.
var retryDelays = []time.Duration{time.Second, 4 * time.Second, 16 * time.Second}

// ErrQuota means that Drive refuses more requests for now.
var ErrQuota = errors.New("Google Drive refuses more requests for now")

// Account gives access to the files of a user.
type Account struct {
	// Client sends the requests. Nil is http.DefaultClient.
	Client *http.Client
	// URL is the address of the API, DefaultURL when empty.
	URL string
	// Token returns an access token that is valid now.
	Token func(ctx context.Context) (string, error)
	// Refused turns the refusal of a token by Drive into an error.
	Refused func(ctx context.Context) error
}

// Reader implements port.Reader and port.Walker on a folder of Drive.
type Reader struct {
	account Account
	folder  string

	mu sync.Mutex
	// files are the files of the listings, by key.
	files map[string]file
	// spent is set once Drive refused a request in spite of the waits: the
	// rest of the run does not ask again.
	spent bool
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

	account.URL = strings.TrimSuffix(cmp.Or(account.URL, DefaultURL), "/")
	if account.Client == nil {
		account.Client = http.DefaultClient
	}

	return &Reader{account: account, folder: id, files: map[string]file{}}, nil
}

// Definition describes the connector. Open gives the account of a user.
func Definition(open func(ownerID string) Account) storage.AccountKind {
	return storage.AccountKind{
		Name:   Kind,
		Fields: []storage.Field{{Key: FolderField, Label: "Lien du dossier à lire"}},
		Open: func(config map[string]string, ownerID string) (port.Reader, error) {
			return New(open(ownerID), config[FolderField])
		},
	}
}

// refusal is what Drive says of a request it refuses.
type refusal struct {
	Error struct {
		Errors []struct {
			Reason string `json:"reason"`
		} `json:"errors"`
	} `json:"error"`
}

func reasonOf(res *http.Response) string {
	defer res.Body.Close()

	var body refusal
	if json.NewDecoder(io.LimitReader(res.Body, 1<<16)).Decode(&body) != nil || len(body.Error.Errors) == 0 {
		return ""
	}

	return body.Error.Errors[0].Reason
}

// get sends a request and returns the answer when Drive accepts it. An error
// names what was asked and the reason of Google, never the address, which
// holds the identifiers of the user.
func (r *Reader) get(ctx context.Context, what, target string, query url.Values) (*http.Response, error) {
	query.Set("supportsAllDrives", "true")

	for attempt := 0; ; attempt++ {
		r.mu.Lock()
		spent := r.spent
		r.mu.Unlock()
		if spent {
			return nil, errors.WithStack(ErrQuota)
		}

		token, err := r.account.Token(ctx)
		if err != nil {
			return nil, err
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.account.URL+target+"?"+query.Encode(), nil)
		if err != nil {
			return nil, errors.WithStack(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)

		res, err := r.account.Client.Do(req)
		if err != nil {
			if cause := (*url.Error)(nil); errors.As(err, &cause) {
				err = cause.Err
			}

			return nil, errors.Wrapf(err, "google drive: %s", what)
		}
		if res.StatusCode == http.StatusOK {
			return res, nil
		}

		reason := reasonOf(res)
		limited := res.StatusCode == http.StatusTooManyRequests ||
			res.StatusCode == http.StatusForbidden && slices.Contains([]string{"rateLimitExceeded", "userRateLimitExceeded", "dailyLimitExceeded", "quotaExceeded"}, reason)

		switch {
		case limited || res.StatusCode >= 500:
		case res.StatusCode == http.StatusUnauthorized && r.account.Refused != nil:
			return nil, r.account.Refused(ctx)
		case res.StatusCode == http.StatusNotFound:
			return nil, errors.Wrapf(port.ErrNotFound, "google drive: %s", what)
		case slices.Contains([]string{"exportSizeLimitExceeded", "cannotDownloadFile", "cannotExportFile", "cannotDownloadAbusiveFile", "fileNotDownloadable"}, reason):
			return nil, errors.Wrapf(port.ErrFileRefused, "google drive: %s", reason)
		default:
			return nil, errors.Errorf("google drive: status %d on %s %s", res.StatusCode, what, reason)
		}

		if attempt >= len(retryDelays) {
			if !limited {
				return nil, errors.Errorf("google drive: status %d on %s", res.StatusCode, what)
			}

			r.mu.Lock()
			r.spent = true
			r.mu.Unlock()

			return nil, errors.WithStack(ErrQuota)
		}

		select {
		case <-ctx.Done():
			return nil, errors.WithStack(ctx.Err())
		case <-time.After(retryDelays[attempt]):
		}
	}
}

func (r *Reader) decode(ctx context.Context, what, target string, query url.Values, out any) error {
	res, err := r.get(ctx, what, target, query)
	if err != nil {
		return err
	}
	defer res.Body.Close()

	if err := json.NewDecoder(io.LimitReader(res.Body, maxListBytes)).Decode(out); err != nil {
		if ctx.Err() != nil {
			return errors.WithStack(ctx.Err())
		}

		return errors.Errorf("google drive: unreadable answer on %s", what)
	}

	return nil
}

// children returns what some folders hold themselves.
func (r *Reader) children(ctx context.Context, folders []string) ([]file, error) {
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
		if err := r.decode(ctx, "a listing", "/files", query, &page); err != nil {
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

// located is a file and the path of its folder.
type located struct {
	file
	dir string
}

// name gives each file its key.
func name(files []located) map[string]file {
	// The oldest file keeps its name when another takes the same.
	slices.SortFunc(files, func(a, b located) int {
		return cmp.Or(cmp.Compare(a.CreatedTime, b.CreatedTime), cmp.Compare(a.ID, b.ID))
	})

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

// Walk implements port.Walker.
func (r *Reader) Walk(ctx context.Context, enter func(dir string) bool) ([]port.ObjectInfo, error) {
	// The listing of a folder that does not exist is empty: this one fails. It
	// also gives the identifier of "root", which the files name.
	var root file
	if err := r.decode(ctx, "the folder", "/files/"+r.folder, url.Values{"fields": {fileFields}}, &root); err != nil {
		return nil, err
	}
	switch {
	case root.ID == "":
		return nil, errors.New("google drive: unreadable answer on the folder")
	case root.Trashed:
		return nil, errors.Wrap(port.ErrNotFound, "google drive: the folder is in the trash")
	case root.MimeType != folderType:
		return nil, errors.Wrap(port.ErrInvalid, "google drive: this is not a folder")
	}

	var (
		files   []located
		failure error
	)
	// The folders seen, with their path, ending with a slash.
	seen := map[string]string{root.ID: ""}
	level := []string{root.ID}

	for len(level) > 0 && failure == nil {
		batches := slices.Collect(slices.Chunk(level, folderBatch))
		found := make([][]file, len(batches))

		group, groupCtx := errgroup.WithContext(ctx)
		group.SetLimit(scanRequests)
		for i, batch := range batches {
			group.Go(func() error {
				var err error
				found[i], err = r.children(groupCtx, batch)

				return err
			})
		}
		failure = group.Wait()

		level = nil
		for _, f := range slices.Concat(found...) {
			if f.ID == "" || f.Trashed || len(f.Parents) == 0 {
				continue
			}
			dir, ok := seen[f.Parents[0]]
			if !ok {
				continue
			}

			if f.MimeType != folderType {
				files = append(files, located{file: f, dir: dir})

				continue
			}
			if _, again := seen[f.ID]; again {
				continue
			}
			sub := dir + segment(f.Name)
			seen[f.ID] = sub + "/"
			if enter(sub) {
				level = append(level, f.ID)
			}
		}
	}

	// Out of time, what was seen is enough for a check.
	if failure != nil && !errors.Is(failure, context.DeadlineExceeded) {
		return nil, failure
	}

	keys := name(files)

	r.mu.Lock()
	maps.Copy(r.files, keys)
	r.mu.Unlock()

	objects := make([]port.ObjectInfo, 0, len(keys))
	for key, f := range keys {
		objects = append(objects, f.info(key))
	}
	slices.SortFunc(objects, func(a, b port.ObjectInfo) int { return cmp.Compare(a.Key, b.Key) })

	return objects, failure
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
