package gdrive_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/pkg/errors"

	"github.com/bornholm/lightness/internal/adapter/storage/gdrive"
	"github.com/bornholm/lightness/internal/adapter/storage/storagetest"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/testkit"
)

const workspaces = "folder-spaces"

func account(drive *testkit.Drive) gdrive.Account {
	return gdrive.Account{
		URL: drive.URL, UploadURL: drive.URL + "/upload",
		Token:   func(context.Context) (string, error) { return "t", nil },
		Refused: func(context.Context) error { return port.ErrReauthRequired },
	}
}

func connector(t *testing.T) (*testkit.Drive, *gdrive.Connector) {
	t.Helper()
	gdrive.SetRetryDelays(t, time.Millisecond, time.Millisecond)

	drive := testkit.NewDrive(t)
	drive.PageSize = 1000
	drive.Put(file(workspaces, testkit.DriveRoot, "Espaces", testkit.DriveFolder, ""))

	return drive, gdrive.NewConnector(account(drive), workspaces)
}

func save(t *testing.T, c port.Connector, key, content string) {
	t.Helper()

	if err := c.WriteProvisional(t.Context(), "w/.lightness/staging/x", strings.NewReader(content)); err != nil {
		t.Fatalf("write %s: %+v", key, err)
	}
	if err := c.Commit(t.Context(), "w/.lightness/staging/x", key); err != nil {
		t.Fatalf("commit %s: %+v", key, err)
	}
}

func TestConnector(t *testing.T) {
	_, c := connector(t)
	storagetest.Run(t, c)
}

// A server that starts knows nothing: every step finds its files by name.
func TestConnector_NothingRemembered(t *testing.T) {
	drive, _ := connector(t)
	storagetest.Run(t, forgetful{drive})
}

type forgetful struct{ drive *testkit.Drive }

func (f forgetful) fresh() *gdrive.Connector {
	return gdrive.NewConnector(account(f.drive), workspaces)
}

func (f forgetful) Read(ctx context.Context, key string) (io.ReadCloser, error) {
	return f.fresh().Read(ctx, key)
}

func (f forgetful) Stat(ctx context.Context, key string) (int64, error) {
	return f.fresh().Stat(ctx, key)
}

func (f forgetful) WriteProvisional(ctx context.Context, key string, content io.Reader) error {
	return f.fresh().WriteProvisional(ctx, key, content)
}

func (f forgetful) Commit(ctx context.Context, provisionalKey, key string) error {
	return f.fresh().Commit(ctx, provisionalKey, key)
}

func (f forgetful) Delete(ctx context.Context, key string) error { return f.fresh().Delete(ctx, key) }

func (f forgetful) DeletePrefix(ctx context.Context, prefix string) error {
	return f.fresh().DeletePrefix(ctx, prefix)
}

func (f forgetful) List(ctx context.Context, prefix string) ([]string, error) {
	return f.fresh().List(ctx, prefix)
}

func (f forgetful) Scan(ctx context.Context, prefix string) ([]port.ObjectInfo, error) {
	return f.fresh().Scan(ctx, prefix)
}

// The listings of Drive may miss what was just written, or show what was just
// removed. Neither changes what a workspace sees.
func TestConnector_LateListings(t *testing.T) {
	drive, c := connector(t)
	save(t, c, "w/a.md", "un")
	save(t, c, "w/b.md", "deux")
	drive.Freeze(true)

	save(t, c, "w/a.md", "un, modifié")
	save(t, c, "w/notes/c.md", "trois")
	if err := c.Delete(t.Context(), "w/b.md"); err != nil {
		t.Fatal(err)
	}

	objects, err := c.Scan(t.Context(), "w/")
	if err != nil || keys(objects) != "w/a.md\nw/notes/c.md" {
		t.Fatalf("scan = %q, %v", keys(objects), err)
	}
	if size, err := c.Stat(t.Context(), "w/notes/c.md"); err != nil || size != 5 {
		t.Errorf("stat = %d, %v", size, err)
	}
	if _, err := c.Stat(t.Context(), "w/b.md"); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("a removed file: %v", err)
	}

	drive.Freeze(false)
	after, err := c.Scan(t.Context(), "w/")
	if err != nil || len(after) != 2 || after[0].Tag != objects[0].Tag {
		t.Errorf("the tags moved when the listing caught up: %+v then %+v, %v", objects, after, err)
	}

	// What the user does in Drive wins over what is remembered.
	f := drive.Files()["Espaces/w/a.md"]
	f.Trashed = true
	drive.Put(f)
	if objects, err := c.Scan(t.Context(), "w/"); err != nil || keys(objects) != "w/notes/c.md" {
		t.Errorf("after a removal in Drive: %q, %v", keys(objects), err)
	}
}

// A file the user sees in Drive keeps its identity, and its type.
func TestConnector_KeepsTheFile(t *testing.T) {
	drive, c := connector(t)
	save(t, c, "w/Rapport.docx", "v1")

	before := drive.Files()["Espaces/w/Rapport.docx"]
	if !strings.HasSuffix(before.MimeType, "wordprocessingml.document") {
		t.Errorf("type = %s", before.MimeType)
	}
	save(t, c, "w/Rapport.docx", "v2")
	if after := drive.Files()["Espaces/w/Rapport.docx"]; after.ID != before.ID || after.Content != "v2" || after.MimeType != before.MimeType {
		t.Errorf("after a change: %+v, was %+v", after, before)
	}
	for p := range drive.Files() {
		if strings.Contains(p, "staging/") {
			t.Errorf("left behind: %s", p)
		}
	}

	// More than one request takes.
	big := strings.Repeat("0123456789", 600_000)
	save(t, c, "w/gros.bin", big)
	save(t, c, "w/gros.bin", big+"!")
	if got := drive.Files()["Espaces/w/gros.bin"].Content; got != big+"!" {
		t.Errorf("%d bytes", len(got))
	}
}

// A Google document, a shortcut, a name no key gives back and a second file of
// a same name are left alone.
func TestConnector_LeavesTheRest(t *testing.T) {
	drive, c := connector(t)
	save(t, c, "w/a.md", "a")
	w := drive.Files()["Espaces/w"].ID
	twin := file("file-twin-01", w, "a.md", "text/markdown", "autre")
	twin.Created = "2026-12-01T00:00:00Z"
	drive.Put(twin,
		file("file-doc0000", w, "Compte rendu", testkit.DriveDoc, ""), file("file-slash00", w, "a/b.md", "text/markdown", "x"),
		file("file-case000", w, "A.MD", "text/markdown", "majuscules"),
	)

	objects, err := c.Scan(t.Context(), "w/")
	if err != nil || keys(objects) != "w/A.MD\nw/a.md" {
		t.Errorf("scan = %q, %v", keys(objects), err)
	}
	fresh := gdrive.NewConnector(account(drive), workspaces)
	if got := read(t, fresh, "w/a.md"); got != "a" {
		t.Errorf("content = %q", got)
	}
}

// The folder of the location is gone: an empty listing would remove the files
// of the workspaces.
func TestConnector_FolderGone(t *testing.T) {
	drive, c := connector(t)
	save(t, c, "w/a.md", "a")

	root := drive.Files()["Espaces"]
	root.Trashed = true
	drive.Put(root)
	if objects, err := c.Scan(t.Context(), "w/"); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("scan = %+v, %v", objects, err)
	}
	if err := c.WriteProvisional(t.Context(), "w/b.md", strings.NewReader("b")); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("a write in the trash: %v", err)
	}

	// The folder of a workspace went away, and its identifier is remembered:
	// the write makes another.
	root.Trashed = false
	drive.Put(root)
	w := drive.Files()["Espaces/w"]
	w.Trashed = true
	drive.Put(w)
	save(t, c, "w/c.md", "c")
	if _, ok := drive.Files()["Espaces/w/c.md"]; !ok {
		t.Errorf("files = %v", drive.Files())
	}
}

// A listing that still shows a folder erased since is an error: it says nothing
// of the other files.
func TestConnector_FolderErased(t *testing.T) {
	drive, c := connector(t)
	save(t, c, "w/a.md", "a")
	save(t, c, "w/vieux/b.md", "b")

	drive.Freeze(true)
	drive.Erase(drive.Files()["Espaces/w/vieux/b.md"].ID)
	drive.Erase(drive.Files()["Espaces/w/vieux"].ID)
	if objects, err := c.Scan(t.Context(), "w/"); err == nil {
		t.Errorf("scan = %q", keys(objects))
	}

	drive.Freeze(false)
	if objects, err := c.Scan(t.Context(), "w/"); err != nil || keys(objects) != "w/a.md" {
		t.Errorf("once the listing follows: %q, %v", keys(objects), err)
	}

	// The folder of the workspace itself is not there: that is an answer.
	if objects, err := c.Scan(t.Context(), "autre/"); err != nil || len(objects) != 0 {
		t.Errorf("a prefix that does not exist: %+v, %v", objects, err)
	}
}

// An answer that got lost does not make a second file.
func TestConnector_SentAgain(t *testing.T) {
	drive, c := connector(t)

	lost := map[string]bool{}
	drive.Lose(func(r *http.Request) bool {
		key := r.Method + strings.SplitN(r.URL.Path, "/files", 2)[0]
		again := lost[key]
		lost[key] = true

		return r.Method != http.MethodGet && !again
	})
	save(t, c, "w/a.md", "a")

	n := 0
	for p := range drive.Files() {
		if !strings.Contains(p, ".lightness") {
			n++
		}
	}
	// The folder of the location, w and a.md.
	if n != 3 || len(lost) < 3 {
		t.Errorf("files = %v, after %v", drive.Files(), lost)
	}
}

func TestConnector_Full(t *testing.T) {
	drive, c := connector(t)
	drive.Refuse(func(r *http.Request) *testkit.DriveRefusal {
		if strings.HasPrefix(r.URL.Path, "/upload") {
			return &testkit.DriveRefusal{Status: 403, Reason: "storageQuotaExceeded"}
		}

		return nil
	})
	if err := c.WriteProvisional(t.Context(), "w/a.md", strings.NewReader("a")); !errors.Is(err, port.ErrStorageFull) {
		t.Errorf("err = %v", err)
	}
}

func TestPrepareFolder(t *testing.T) {
	drive, _ := connector(t)

	first, err := gdrive.PrepareFolder(t.Context(), account(drive), "")
	if err != nil || drive.Files()[gdrive.DefaultFolder].ID != first {
		t.Fatalf("%q, %v", first, err)
	}
	if second, err := gdrive.PrepareFolder(t.Context(), account(drive), " "); err != nil || second != first {
		t.Errorf("a second time: %q, %v", second, err)
	}
	if id, err := gdrive.PrepareFolder(t.Context(), account(drive), "https://drive.google.com/drive/folders/"+workspaces); err != nil || id != workspaces {
		t.Errorf("by its link: %q, %v", id, err)
	}
	if _, err := gdrive.PrepareFolder(t.Context(), account(drive), "folder-gone0"); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("a folder that is not there: %v", err)
	}
}

// Every request is a wait for the user: the count of a save does not grow
// unnoticed.
func TestConnector_Requests(t *testing.T) {
	drive, c := connector(t)
	save(t, c, "w/.lightness/objects/a", "a")
	save(t, c, "w/a.md", "a")

	for key, most := range map[string]int{"w/.lightness/objects/b": 5, "w/b.md": 7, "w/a.md": 7} {
		before := len(drive.Requests())
		save(t, c, key, "contenu de "+key)
		if n := len(drive.Requests()) - before; n > most {
			t.Errorf("%s took %d requests: %v", key, n, drive.Requests()[before:])
		} else {
			t.Logf("%s: %d", key, n)
		}
	}
}

// Drive may cut any answer into pages: a file on the second one is there.
func TestConnector_LookupInPages(t *testing.T) {
	drive, c := connector(t)
	save(t, c, "w/a.md", "a")
	drive.PageSize = 1
	folder := drive.Files()["Espaces/w"].ID
	// The names differ by their case, which the lookups of Drive may not mind.
	// Its identifier puts this file on the first page.
	drive.Put(file("0-upper", folder, "A.md", "text/markdown", "A"))

	fresh := gdrive.NewConnector(account(drive), workspaces)
	if err := fresh.WriteProvisional(t.Context(), "w/a.md", strings.NewReader("b")); err != nil {
		t.Fatalf("%+v", err)
	}
	if f := drive.Files()["Espaces/w/a.md"]; f.Content != "b" || drive.Count("a.md") != 1 || drive.Count("A.md") != 1 {
		t.Errorf("a.md = %q, %d times", f.Content, drive.Count("a.md"))
	}
}

// An upload that was cut starts again from its beginning: Drive does not take
// the whole content twice at the same address.
func TestConnector_LargeUploadCut(t *testing.T) {
	drive, c := connector(t)
	sent := map[string]int{}
	drive.Refuse(func(r *http.Request) *testkit.DriveRefusal {
		if r.Method != http.MethodPut {
			return nil
		}
		sent[r.URL.Path]++
		switch {
		case len(sent) == 1 && sent[r.URL.Path] == 1:
			return &testkit.DriveRefusal{Status: 503}
		case sent[r.URL.Path] > 1:
			return &testkit.DriveRefusal{Status: 400, Reason: "invalidContentRange"}
		}

		return nil
	})

	large := strings.Repeat("0123456789", 600_000)
	save(t, c, "w/large.bin", large)
	if f := drive.Files()["Espaces/w/large.bin"]; f.Content != large || len(sent) != 2 {
		t.Errorf("%d bytes, after %v", len(f.Content), sent)
	}
}

func TestDefinition_ForgetsUnusedLocations(t *testing.T) {
	now := time.Now()
	if n := gdrive.Remembered(now, now.Add(time.Minute)); n != 2 {
		t.Errorf("%d locations remembered, want both", n)
	}
	if n := gdrive.Remembered(now, now.Add(2*time.Hour)); n != 1 {
		t.Errorf("%d locations remembered, want the last", n)
	}
}

// A Drive that keeps refusing is left alone, as for any other request.
func TestConnector_LargeUploadRefused(t *testing.T) {
	drive, c := connector(t)
	sent := 0
	drive.Refuse(func(r *http.Request) *testkit.DriveRefusal {
		if r.Method != http.MethodPut {
			return nil
		}
		sent++

		return &testkit.DriveRefusal{Status: 429, Reason: "rateLimitExceeded"}
	})

	large := strings.Repeat("x", 6_000_000)
	for range 2 {
		if err := c.WriteProvisional(t.Context(), "w/large.bin", strings.NewReader(large)); !errors.Is(err, gdrive.ErrQuota) {
			t.Errorf("err = %v", err)
		}
	}
	// The first try and its two retries, then nothing.
	if sent != 3 {
		t.Errorf("%d uploads", sent)
	}
}
