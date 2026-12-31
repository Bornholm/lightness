package gdrive_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/pkg/errors"

	"github.com/bornholm/lightness/internal/adapter/storage/gdrive"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/testkit"
)

func reader(t *testing.T, drive *testkit.Drive, folder string) *gdrive.Reader {
	t.Helper()

	r, err := gdrive.New(gdrive.Account{
		URL: drive.URL, Token: func(context.Context) (string, error) { return "t", nil },
		Refused: func(context.Context) error { return port.ErrReauthRequired },
	}, folder)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	return r
}

func keys(objects []port.ObjectInfo) string {
	names := make([]string, len(objects))
	for i, object := range objects {
		names[i] = object.Key
	}

	return strings.Join(names, "\n")
}

func scan(t *testing.T, r port.Reader) []port.ObjectInfo {
	t.Helper()

	objects, err := r.Scan(t.Context(), "")
	if err != nil {
		t.Fatalf("%+v", err)
	}

	return objects
}

func read(t *testing.T, r port.Reader, key string) string {
	t.Helper()

	content, err := r.Read(t.Context(), key)
	if err != nil {
		t.Fatalf("%s: %+v", key, err)
	}
	defer content.Close()

	data, err := io.ReadAll(content)
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}

func file(id, parent, name, mime, content string) testkit.DriveFile {
	return testkit.DriveFile{ID: id, Parents: []string{parent}, Name: name, MimeType: mime, Content: content, Created: "2026-01-01T00:00:00Z", Modified: "2026-01-02T00:00:00Z"}
}

// listed counts the listings among requests.
func listed(requests []string) int {
	n := 0
	for _, request := range requests {
		if strings.HasPrefix(request, "/files?") {
			n++
		}
	}

	return n
}

func TestReader(t *testing.T) {
	drive := testkit.NewDrive(t)
	root := testkit.DriveRoot
	// The oldest of three keeps the name, though its identifier comes last.
	oldest := file("file-same-09", root, "trio.txt", "text/plain", "ancien")
	oldest.Created = "2025-06-01T00:00:00Z"
	drive.Put(
		oldest,
		file("file-same-01", root, "trio.txt", "text/plain", "récent"),
		file("file-same-02", root, "trio.txt", "text/plain", "récent aussi"),
		file("folder-aaaa", root, "Projets", testkit.DriveFolder, ""),
		file("folder-bbbb", "folder-aaaa", "2026/été", testkit.DriveFolder, ""),
		file("file-notes00", "folder-bbbb", "notes.md", "text/markdown", "# Notes"),
		file("file-doc0000", "folder-aaaa", "Compte rendu", testkit.DriveDoc, "docx!"),
		file("file-doc1111", "folder-aaaa", "Déjà.docx", testkit.DriveDoc, "docx?"),
		file("file-sheet00", root, "Budget", testkit.DriveSheet, "xlsx!"),
		file("file-form000", root, "Sondage", "application/vnd.google-apps.form", ""),
		file("file-link000", root, "Raccourci", "application/vnd.google-apps.shortcut", ""),
		file("file-twin-01", root, "double.txt", "text/plain", "un"),
		file("file-twin-02", root, "double.txt", "text/plain", "deux"),
	)

	r := reader(t, drive, "")
	want := strings.Join([]string{
		"Budget.xlsx", "Projets/2026_été/notes.md", "Projets/Compte rendu.docx", "Projets/Déjà.docx", "double (-twin-02).txt", "double.txt",
		"trio (-same-01).txt", "trio (-same-02).txt", "trio.txt",
	}, "\n")
	objects := scan(t, r)
	if got := keys(objects); got != want {
		t.Fatalf("keys:\n%s\nwant:\n%s", got, want)
	}

	for key, want := range map[string]string{
		"Projets/2026_été/notes.md": "# Notes", "Projets/Compte rendu.docx": "docx!", "Budget.xlsx": "xlsx!", "double.txt": "un", "double (-twin-02).txt": "deux",
		"trio.txt": "ancien", "trio (-same-01).txt": "récent",
	} {
		if got := read(t, r, key); got != want {
			t.Errorf("%s = %q", key, got)
		}
	}
	if _, err := r.Read(t.Context(), "absent.md"); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("a missing file: %v", err)
	}

	// The tag changes with the file, and a prefix bounds the listing.
	changed := file("file-notes00", "folder-bbbb", "notes.md", "text/markdown", "# Notes 2")
	changed.Modified = "2026-01-03T00:00:00Z"
	drive.Put(changed)
	after, err := r.Scan(t.Context(), "Projets/2026_été/")
	if err != nil || len(after) != 1 || after[0].Tag == objects[1].Tag {
		t.Errorf("after a change: %+v, %v", after, err)
	}

	// A folder by its link.
	inner := reader(t, drive, "https://drive.google.com/drive/u/0/folders/folder-aaaa?usp=sharing")
	if got := keys(scan(t, inner)); got != "2026_été/notes.md\nCompte rendu.docx\nDéjà.docx" {
		t.Errorf("keys of the folder:\n%s", got)
	}
	if got := read(t, reader(t, drive, "folder-aaaa"), "2026_été/notes.md"); got != "# Notes 2" {
		t.Errorf("without a listing first: %q", got)
	}
}

// A folder no pattern needs is not listed, and folders share the listings.
func TestReader_Walk(t *testing.T) {
	drive := testkit.NewDrive(t)
	drive.PageSize = 1000
	for i := range 100 {
		id := fmt.Sprintf("folder-%04d", i)
		drive.Put(file(id, testkit.DriveRoot, fmt.Sprintf("d%02d", i), testkit.DriveFolder, ""), file(fmt.Sprintf("file-in-%04d", i), id, "a.md", "text/markdown", "a"))
	}

	r := reader(t, drive, "")
	if objects := scan(t, r); len(objects) != 100 {
		t.Errorf("%d files", len(objects))
	}
	if n := listed(drive.Requests()); n != 4 {
		t.Errorf("%d listings, for the root and three batches of folders", n)
	}

	before := len(drive.Requests())
	objects, err := r.Walk(t.Context(), func(dir string) bool { return dir == "d07" })
	if err != nil || keys(objects) != "d07/a.md" {
		t.Errorf("walk = %s, %v", keys(objects), err)
	}
	for _, request := range drive.Requests()[before:] {
		if strings.Contains(request, "folder-0008") {
			t.Error("a folder left out was listed")
		}
	}
}

func TestReader_Failures(t *testing.T) {
	gdrive.SetRetryDelays(t, time.Millisecond, time.Millisecond)

	drive := testkit.NewDrive(t)
	drive.Put(file("file-notes00", testkit.DriveRoot, "a.md", "text/markdown", "a"), file("file-doc0000", testkit.DriveRoot, "Livre", testkit.DriveDoc, "x"))

	// A folder that is gone, in the trash or not a folder is an error, never an
	// empty listing.
	bin := file("folder-trash", testkit.DriveRoot, "Vieux", testkit.DriveFolder, "")
	bin.Trashed = true
	drive.Put(bin)
	for folder, want := range map[string]error{"folder-gone0": port.ErrNotFound, "folder-trash": port.ErrNotFound, "file-notes00": port.ErrInvalid} {
		if _, err := reader(t, drive, folder).Scan(t.Context(), ""); !errors.Is(err, want) {
			t.Errorf("%s: %v", folder, err)
		}
	}

	r := reader(t, drive, "")
	scan(t, r)

	answers := func(refusals ...testkit.DriveRefusal) {
		drive.Refuse(func(*http.Request) *testkit.DriveRefusal {
			if len(refusals) == 0 {
				return nil
			}
			next := refusals[0]
			refusals = refusals[1:]

			return &next
		})
	}

	// A document too large for an export is refused alone.
	answers(testkit.DriveRefusal{Status: 403, Reason: "exportSizeLimitExceeded"})
	if _, err := r.Read(t.Context(), "Livre.docx"); !errors.Is(err, port.ErrFileRefused) {
		t.Errorf("a document too large: %v", err)
	}
	answers(testkit.DriveRefusal{Status: 401, Reason: "authError"})
	if _, err := r.Read(t.Context(), "a.md"); !errors.Is(err, port.ErrReauthRequired) {
		t.Errorf("a token refused: %v", err)
	}

	// A refusal for the rate and an outage are tried again.
	answers(testkit.DriveRefusal{Status: 403, Reason: "userRateLimitExceeded"}, testkit.DriveRefusal{Status: 503, Reason: "backendError"})
	if got := read(t, r, "a.md"); got != "a" {
		t.Errorf("after two retries: %q", got)
	}

	// An outage in the middle of a listing is an error, not a shorter listing.
	drive.PageSize = 1
	drive.Refuse(func(r *http.Request) *testkit.DriveRefusal {
		if r.URL.Query().Get("pageToken") == "" {
			return nil
		}

		return &testkit.DriveRefusal{Status: 500, Reason: "internalError"}
	})
	if objects, err := r.Scan(t.Context(), ""); err == nil {
		t.Errorf("a listing cut in the middle: %+v", objects)
	}

	// Past the quota, the rest of the run does not ask again.
	drive.Refuse(func(*http.Request) *testkit.DriveRefusal {
		return &testkit.DriveRefusal{Status: 429, Reason: "rateLimitExceeded"}
	})
	if _, err := r.Read(t.Context(), "a.md"); !errors.Is(err, gdrive.ErrQuota) {
		t.Errorf("past the quota: %v", err)
	}
	before := len(drive.Requests())
	if _, err := r.Scan(t.Context(), ""); !errors.Is(err, gdrive.ErrQuota) || len(drive.Requests()) != before {
		t.Errorf("asked again past the quota: %v", err)
	}
}

func TestParseFolder(t *testing.T) {
	for text, want := range map[string]string{
		"": "root", " 1AbCdEfGhIjKl ": "1AbCdEfGhIjKl",
		"https://drive.google.com/drive/folders/1AbCdEfGhIjKl":        "1AbCdEfGhIjKl",
		"https://drive.google.com/open?id=1AbCdEfGhIjKl":              "1AbCdEfGhIjKl",
		"https://drive.google.com/drive/u/1/folders/1AbCdEfGhIjKl?x=": "1AbCdEfGhIjKl",
	} {
		if got, err := gdrive.ParseFolder(text); err != nil || got != want {
			t.Errorf("%q = %q, %v", text, got, err)
		}
	}
	for _, text := range []string{"x", "a' or 'b' in parents", "https://exemple.fr/folders/1AbCdEfGhIjKl", "https://drive.google.com/drive/my-drive"} {
		if got, err := gdrive.ParseFolder(text); !errors.Is(err, port.ErrInvalid) {
			t.Errorf("%q = %q, %v", text, got, err)
		}
	}
}
