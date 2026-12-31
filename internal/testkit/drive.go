package testkit

import (
	"crypto/md5"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// DriveFile is a file or a folder of a fake Google Drive.
type DriveFile struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Parents  []string `json:"parents,omitempty"`
	MimeType string   `json:"mimeType"`
	Size     string   `json:"size,omitempty"`
	Created  string   `json:"createdTime,omitempty"`
	Modified string   `json:"modifiedTime,omitempty"`
	Trashed  bool     `json:"trashed,omitempty"`
	MD5      string   `json:"md5Checksum,omitempty"`

	Content string `json:"-"`
}

// The types of the native files of Google.
const (
	DriveFolder = "application/vnd.google-apps.folder"
	DriveDoc    = "application/vnd.google-apps.document"
	DriveSheet  = "application/vnd.google-apps.spreadsheet"
)

// DriveRoot is the identifier of the root of a fake Drive. The API also takes
// "root" for it.
const DriveRoot = "0AFakeRootFolder"

// DriveRefusal is an answer of the API that is not a success.
type DriveRefusal struct {
	Status int
	Reason string
}

// Drive is a fake of the Drive API, for what lightness calls.
type Drive struct {
	*httptest.Server
	// PageSize bounds the pages of the listings.
	PageSize int

	mu       sync.Mutex
	files    map[string]DriveFile
	requests []string
	refuse   func(r *http.Request) *DriveRefusal
	lose     func(r *http.Request) bool
	bearer   func(header http.Header) bool
	// late is what the listings show, when they lag behind the writes.
	late     map[string]DriveFile
	sessions map[string]driveUpload
	made     int
}

// driveUpload is a resumable upload in progress.
type driveUpload struct {
	id   string
	meta map[string]any
}

// NewDrive starts a fake Drive with an empty root.
func NewDrive(t *testing.T) *Drive {
	t.Helper()

	d := &Drive{PageSize: 2, files: map[string]DriveFile{}, sessions: map[string]driveUpload{}}
	d.Put(DriveFile{ID: DriveRoot, Name: "Mon Drive", MimeType: DriveFolder})

	mux := http.NewServeMux()
	mux.HandleFunc("GET /files", d.list)
	mux.HandleFunc("GET /files/{id}", d.file)
	mux.HandleFunc("GET /files/{id}/export", d.export)
	mux.HandleFunc("GET /files/generateIds", d.generate)
	mux.HandleFunc("POST /files", d.create)
	mux.HandleFunc("PATCH /files/{id}", d.patch)
	mux.HandleFunc("DELETE /files/{id}", d.remove)
	mux.HandleFunc("POST /upload/files", d.upload)
	mux.HandleFunc("PATCH /upload/files/{id}", d.upload)
	mux.HandleFunc("PUT /upload/session/{session}", d.finish)

	d.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		d.requests = append(d.requests, r.URL.Path+"?"+r.URL.RawQuery)
		refuse, bearer, lose := d.refuse, d.bearer, d.lose
		d.mu.Unlock()

		if bearer != nil && !bearer(r.Header) {
			refusal(w, http.StatusUnauthorized, "authError")

			return
		}
		if refuse != nil {
			if answer := refuse(r); answer != nil {
				refusal(w, answer.Status, answer.Reason)

				return
			}
		}
		if lose != nil && lose(r) {
			mux.ServeHTTP(httptest.NewRecorder(), r)
			refusal(w, http.StatusServiceUnavailable, "backendError")

			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(d.Close)

	return d
}

func refusal(w http.ResponseWriter, status int, reason string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	fmt.Fprintf(w, `{"error":{"code":%d,"errors":[{"reason":%q}]}}`, status, reason)
}

// Put adds or replaces files.
func (d *Drive) Put(files ...DriveFile) {
	d.mu.Lock()
	defer d.mu.Unlock()

	for _, f := range files {
		if f.Size == "" && f.MimeType != DriveFolder {
			f.Size = strconv.Itoa(len(f.Content))
		}
		if !strings.HasPrefix(f.MimeType, "application/vnd.google-apps.") {
			f.MD5 = fmt.Sprintf("%x", md5.Sum([]byte(f.Content)))
		}
		d.files[f.ID] = f
	}
}

// Require refuses the requests bearer does not accept, with 401.
func (d *Drive) Require(bearer func(header http.Header) bool) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.bearer = bearer
}

// Refuse answers what refuse returns, unless nil.
func (d *Drive) Refuse(refuse func(r *http.Request) *DriveRefusal) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.refuse = refuse
}

// Lose does what the requests lose picks ask, then answers that it failed.
func (d *Drive) Lose(lose func(r *http.Request) bool) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.lose = lose
}

// Requests returns the paths and queries received so far.
func (d *Drive) Requests() []string {
	d.mu.Lock()
	defer d.mu.Unlock()

	return slices.Clone(d.requests)
}

// Count tells how many files have exactly this name, out of the trash.
func (d *Drive) Count(name string) int {
	d.mu.Lock()
	defer d.mu.Unlock()

	n := 0
	for _, f := range d.files {
		if f.Name == name && !trashed(d.files, f) {
			n++
		}
	}

	return n
}

// Erase removes a file for good, without the trash.
func (d *Drive) Erase(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()

	delete(d.files, id)
}

// Freeze keeps the listings as they are now, or lets them follow again.
func (d *Drive) Freeze(on bool) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.late = nil
	if on {
		d.late = maps.Clone(d.files)
	}
}

// Files returns the files out of the trash, by path under the root.
func (d *Drive) Files() map[string]DriveFile {
	d.mu.Lock()
	defer d.mu.Unlock()

	found := map[string]DriveFile{}
	for _, f := range d.files {
		if f.ID == DriveRoot || trashed(d.files, f) {
			continue
		}
		p := f.Name
		for at := d.files[f.Parents[0]]; at.ID != DriveRoot && at.ID != ""; at = d.files[at.Parents[0]] {
			p = at.Name + "/" + p
		}
		found[p] = f
	}

	return found
}

// trashed tells whether a file is in the trash, by itself or with a folder.
func trashed(files map[string]DriveFile, f DriveFile) bool {
	for {
		if f.Trashed {
			return true
		}
		if len(f.Parents) == 0 {
			return false
		}
		f = files[f.Parents[0]]
	}
}

func (d *Drive) lookup(id string) (DriveFile, bool) {
	if id == "root" {
		id = DriveRoot
	}
	f, ok := d.files[id]
	f.Trashed = ok && trashed(d.files, f)

	return f, ok
}

func (d *Drive) get(w http.ResponseWriter, r *http.Request) (DriveFile, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()

	f, ok := d.lookup(r.PathValue("id"))
	if !ok {
		refusal(w, http.StatusNotFound, "notFound")
	}

	return f, ok
}

func (d *Drive) generate(w http.ResponseWriter, r *http.Request) {
	count, _ := strconv.Atoi(r.URL.Query().Get("count"))

	d.mu.Lock()
	defer d.mu.Unlock()

	ids := []string{}
	for range count {
		d.made++
		ids = append(ids, fmt.Sprintf("made-%08d", d.made))
	}
	writeJSON(w, map[string][]string{"ids": ids})
}

// store applies a description and a content to a file, created when it has no
// identifier yet. A nil content leaves the one there is.
func (d *Drive) store(w http.ResponseWriter, id string, meta map[string]any, content *string) {
	d.mu.Lock()
	defer d.mu.Unlock()

	text := func(key string) string { value, _ := meta[key].(string); return value }

	f, ok := d.lookup(id)
	switch {
	case id != "" && !ok:
		refusal(w, http.StatusNotFound, "notFound")

		return
	case id == "":
		if _, taken := d.files[text("id")]; taken {
			w.WriteHeader(http.StatusConflict)

			return
		}
		parents, _ := meta["parents"].([]any)
		if len(parents) != 1 {
			refusal(w, http.StatusBadRequest, "invalid")

			return
		}
		parent, known := d.lookup(parents[0].(string))
		if !known {
			refusal(w, http.StatusNotFound, "notFound")

			return
		}
		f = DriveFile{ID: text("id"), Parents: []string{parent.ID}, MimeType: text("mimeType")}
		// Each file is younger than the one before.
		d.made++
		f.Created = time.Date(2026, 6, 1, 0, 0, d.made, 0, time.UTC).Format(time.RFC3339)
	}

	f.Trashed = d.files[f.ID].Trashed
	if name, set := meta["name"]; set {
		f.Name = name.(string)
	}
	if value, set := meta["trashed"]; set {
		f.Trashed = value.(bool)
	}
	if content != nil {
		f.Content = *content
		f.Size, f.MD5 = strconv.Itoa(len(f.Content)), fmt.Sprintf("%x", md5.Sum([]byte(f.Content)))
		d.made++
		f.Modified = time.Date(2026, 6, 1, 0, 0, d.made, 0, time.UTC).Format(time.RFC3339)
	}
	d.files[f.ID] = f
	f.Trashed = trashed(d.files, f)
	writeJSON(w, f)
}

func (d *Drive) create(w http.ResponseWriter, r *http.Request) {
	var meta map[string]any
	if json.NewDecoder(r.Body).Decode(&meta) != nil {
		refusal(w, http.StatusBadRequest, "parseError")

		return
	}
	d.store(w, "", meta, nil)
}

func (d *Drive) patch(w http.ResponseWriter, r *http.Request) {
	var meta map[string]any
	if json.NewDecoder(r.Body).Decode(&meta) != nil {
		refusal(w, http.StatusBadRequest, "parseError")

		return
	}

	if parent := r.URL.Query().Get("addParents"); parent != "" {
		d.mu.Lock()
		f, ok := d.lookup(r.PathValue("id"))
		target, known := d.lookup(parent)
		if ok && known && slices.Equal(f.Parents, strings.Split(r.URL.Query().Get("removeParents"), ",")) {
			f.Parents, f.Trashed = []string{target.ID}, d.files[f.ID].Trashed
			d.files[f.ID] = f
		} else if ok {
			refusal(w, http.StatusNotFound, "notFound")
			d.mu.Unlock()

			return
		}
		d.mu.Unlock()
	}
	d.store(w, r.PathValue("id"), meta, nil)
}

func (d *Drive) remove(w http.ResponseWriter, r *http.Request) {
	if f, ok := d.get(w, r); ok {
		d.mu.Lock()
		delete(d.files, f.ID)
		d.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}
}

func (d *Drive) upload(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	if r.URL.Query().Get("uploadType") == "resumable" {
		var meta map[string]any
		if json.NewDecoder(r.Body).Decode(&meta) != nil {
			refusal(w, http.StatusBadRequest, "parseError")

			return
		}
		d.mu.Lock()
		d.made++
		session := strconv.Itoa(d.made)
		d.sessions[session] = driveUpload{id: id, meta: meta}
		d.mu.Unlock()
		w.Header().Set("Location", d.URL+"/upload/session/"+session+"?upload_id=x")

		return
	}

	kind, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if kind != "multipart/related" || r.ContentLength > 5<<20 {
		refusal(w, http.StatusBadRequest, "badContent")

		return
	}
	parts := multipart.NewReader(r.Body, params["boundary"])

	var meta map[string]any
	first, err := parts.NextPart()
	if err != nil || json.NewDecoder(first).Decode(&meta) != nil {
		refusal(w, http.StatusBadRequest, "parseError")

		return
	}
	second, err := parts.NextPart()
	if err != nil {
		refusal(w, http.StatusBadRequest, "badContent")

		return
	}
	data, _ := io.ReadAll(second)
	content := string(data)
	d.store(w, id, meta, &content)
}

func (d *Drive) finish(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	upload, ok := d.sessions[r.PathValue("session")]
	d.mu.Unlock()
	if !ok {
		refusal(w, http.StatusNotFound, "notFound")

		return
	}
	data, _ := io.ReadAll(r.Body)
	content := string(data)
	d.store(w, upload.id, upload.meta, &content)
}

func (d *Drive) file(w http.ResponseWriter, r *http.Request) {
	f, ok := d.get(w, r)
	switch {
	case !ok:
	case r.URL.Query().Get("alt") != "media":
		writeJSON(w, f)
	case strings.HasPrefix(f.MimeType, "application/vnd.google-apps."):
		refusal(w, http.StatusForbidden, "fileNotDownloadable")
	default:
		_, _ = w.Write([]byte(f.Content))
	}
}

func (d *Drive) export(w http.ResponseWriter, r *http.Request) {
	f, ok := d.get(w, r)
	switch {
	case !ok:
	case !strings.HasPrefix(f.MimeType, "application/vnd.google-apps."):
		refusal(w, http.StatusForbidden, "fileNotExportable")
	case r.URL.Query().Get("mimeType") == "":
		refusal(w, http.StatusBadRequest, "required")
	default:
		_, _ = w.Write([]byte(f.Content))
	}
}

var (
	driveQuery  = regexp.MustCompile(`^\(('[A-Za-z0-9_-]+' in parents( or )?)+\) and trashed = false$`)
	driveNamed  = regexp.MustCompile(`^'[A-Za-z0-9_-]+' in parents and name = '((?:[^'\\]|\\.)*)' and trashed = false$`)
	driveParent = regexp.MustCompile(`'([^']+)' in parents`)
)

func (d *Drive) list(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	named := driveNamed.FindStringSubmatch(query.Get("q"))
	if named == nil && !driveQuery.MatchString(query.Get("q")) || query.Get("includeItemsFromAllDrives") != "true" || query.Get("supportsAllDrives") != "true" {
		refusal(w, http.StatusBadRequest, "invalid")

		return
	}

	name := ""
	if named != nil {
		name = strings.NewReplacer(`\\`, `\`, `\'`, `'`).Replace(named[1])
	}

	d.mu.Lock()
	files := d.files
	if d.late != nil {
		files = d.late
	}
	parents := map[string]bool{}
	for _, match := range driveParent.FindAllStringSubmatch(query.Get("q"), -1) {
		parent, ok := d.lookup(match[1])
		if !ok {
			d.mu.Unlock()
			refusal(w, http.StatusNotFound, "notFound")

			return
		}
		parents[parent.ID] = true
	}
	found := []DriveFile{}
	for _, f := range files {
		// Drive does not say whether it minds the case.
		if len(f.Parents) > 0 && parents[f.Parents[0]] && !trashed(files, f) && (named == nil || strings.EqualFold(f.Name, name)) {
			found = append(found, f)
		}
	}
	d.mu.Unlock()
	slices.SortFunc(found, func(a, b DriveFile) int { return strings.Compare(a.ID, b.ID) })

	size, _ := strconv.Atoi(query.Get("pageSize"))
	start, _ := strconv.Atoi(query.Get("pageToken"))
	start = min(start, len(found))
	end := min(start+min(size, d.PageSize), len(found))

	answer := struct {
		Files         []json.RawMessage `json:"files"`
		NextPageToken string            `json:"nextPageToken,omitempty"`
	}{Files: []json.RawMessage{}}
	for _, f := range found[start:end] {
		encoded, _ := json.Marshal(f)
		answer.Files = append(answer.Files, encoded)
	}
	if end < len(found) {
		answer.NextPageToken = strconv.Itoa(end)
	}
	writeJSON(w, answer)
}
