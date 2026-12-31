package testkit

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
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
	bearer   func(header http.Header) bool
}

// NewDrive starts a fake Drive with an empty root.
func NewDrive(t *testing.T) *Drive {
	t.Helper()

	d := &Drive{PageSize: 2, files: map[string]DriveFile{}}
	d.Put(DriveFile{ID: DriveRoot, Name: "Mon Drive", MimeType: DriveFolder})

	mux := http.NewServeMux()
	mux.HandleFunc("GET /files", d.list)
	mux.HandleFunc("GET /files/{id}", d.file)
	mux.HandleFunc("GET /files/{id}/export", d.export)

	d.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		d.requests = append(d.requests, r.URL.Path+"?"+r.URL.RawQuery)
		refuse, bearer := d.refuse, d.bearer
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

// Requests returns the paths and queries received so far.
func (d *Drive) Requests() []string {
	d.mu.Lock()
	defer d.mu.Unlock()

	return slices.Clone(d.requests)
}

func (d *Drive) get(w http.ResponseWriter, r *http.Request) (DriveFile, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()

	id := r.PathValue("id")
	if id == "root" {
		id = DriveRoot
	}
	f, ok := d.files[id]
	if !ok {
		refusal(w, http.StatusNotFound, "notFound")
	}

	return f, ok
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
	driveParent = regexp.MustCompile(`'([^']+)' in parents`)
)

func (d *Drive) list(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	if !driveQuery.MatchString(query.Get("q")) || query.Get("includeItemsFromAllDrives") != "true" || query.Get("supportsAllDrives") != "true" {
		refusal(w, http.StatusBadRequest, "invalid")

		return
	}

	parents := map[string]bool{}
	for _, match := range driveParent.FindAllStringSubmatch(query.Get("q"), -1) {
		parents[match[1]] = true
	}

	d.mu.Lock()
	found := []DriveFile{}
	for _, f := range d.files {
		if len(f.Parents) > 0 && parents[f.Parents[0]] && !f.Trashed {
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
