package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/bornholm/lightness/internal/adapter/storage/local"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
)

// scanned is a connector that only scans, and gives what it holds.
type scanned struct {
	port.Connector

	objects []port.ObjectInfo
}

func (s scanned) Scan(context.Context, string) ([]port.ObjectInfo, error) {
	return s.objects, nil
}

// A name the workspace cannot hold is listed apart, not dropped in
// silence. A decomposed name comes composed, with the key of the location.
func TestFolderFiles(t *testing.T) {
	folder := "notes-abc123"
	workspace := &model.Workspace{ID: "w", Folder: &folder}
	long := strings.Repeat("x", 300) + ".md"
	decomposed := "cafe\u0301.md"

	files, refused, err := folderFiles(context.Background(), scanned{objects: []port.ObjectInfo{
		{Key: workspace.FileKey("a.md"), Tag: "1"},
		{Key: workspace.FileKey(long), Tag: "2"},
		{Key: workspace.FileKey(decomposed), Tag: "3"},
		{Key: workspace.StoragePrefix() + model.DataFolder + "/objects/x", Tag: "4"},
	}}, workspace, model.Manifest{})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if len(files) != 2 || files["a.md"].Tag != "1" || files["café.md"].Key != workspace.FileKey(decomposed) {
		t.Errorf("unexpected files %+v", files)
	}

	if len(refused) != 1 || refused[0] != long {
		t.Errorf("unexpected refused %q", refused)
	}
}

// A copy of a conflict keeps a name the location can hold.
func TestConflictPathLength(t *testing.T) {
	long := strings.Repeat("é", 126) + ".md"
	got, _ := conflictPath("dossier/"+long, "Nextcloud", func(string) bool { return true })

	name := strings.TrimPrefix(got, "dossier/")
	if len(name) > 255 || !strings.HasSuffix(name, " (Nextcloud).md") || !utf8.ValidString(name) {
		t.Errorf("unexpected name %q (%d bytes)", name, len(name))
	}
}

// An "extension" too long for the suffix ends neither in a loop nor past
// 255 bytes.
func TestConflictPathLongExtension(t *testing.T) {
	name := "a." + strings.Repeat("x", 250)
	got, _ := conflictPath(name, strings.Repeat("N", 300), func(string) bool { return true })

	if len(got) > 255 || !strings.HasSuffix(got, ")") {
		t.Errorf("unexpected name %q (%d bytes)", got, len(got))
	}
}

// A name the workspace holds decomposed stays as it is: composing it would
// make it another path.
func TestFolderFilesKeepsAHeldName(t *testing.T) {
	folder := "notes-abc123"
	workspace := &model.Workspace{ID: "w", Folder: &folder}
	decomposed := "cafe\u0301.md"

	files, _, err := folderFiles(context.Background(), scanned{objects: []port.ObjectInfo{
		{Key: workspace.FileKey(decomposed), Tag: "1"},
	}}, workspace, model.Manifest{decomposed: {SHA256: "x"}})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if _, ok := files[decomposed]; !ok || len(files) != 1 {
		t.Errorf("unexpected files %+v", files)
	}
}

// No free name: conflictPath gives up instead of looping.
func TestConflictPathGivesUp(t *testing.T) {
	if _, ok := conflictPath("a.md", "Nextcloud", func(string) bool { return false }); ok {
		t.Errorf("a name was given")
	}
}

// A content read past the limit is refused, whatever size the location
// gave.
func TestImportFileLimit(t *testing.T) {
	connector, err := local.New(t.TempDir())
	if err != nil {
		t.Fatalf("%+v", err)
	}

	folder := "notes-abc123"
	workspace := &model.Workspace{ID: "w", Folder: &folder}
	ctx := context.Background()

	if err := connector.WriteProvisional(ctx, workspace.FileKey("gros.md"), strings.NewReader("0123456789")); err != nil {
		t.Fatalf("%+v", err)
	}

	w := &Workspaces{}

	if _, err := w.importFile(ctx, connector, workspace, workspace.FileKey("gros.md"), 5); !errors.Is(err, errTooLarge) {
		t.Errorf("expected errTooLarge, got %v", err)
	}

	if _, err := w.importFile(ctx, connector, workspace, workspace.FileKey("gros.md"), 10); err != nil {
		t.Errorf("a content at the limit was refused: %v", err)
	}

	// The refused content left no provisional key behind.
	keys, _ := connector.List(ctx, workspace.StoragePrefix()+model.DataFolder+"/staging/")
	if len(keys) != 0 {
		t.Errorf("provisional keys left: %v", keys)
	}
}

// Two names of the folder that differ only by their Unicode form: the
// second is named, not lost from view.
func TestFolderFilesUnicodeCollision(t *testing.T) {
	folder := "notes-abc123"
	workspace := &model.Workspace{ID: "w", Folder: &folder}
	composed, decomposed := "café.md", "cafe\u0301.md"

	files, refused, err := folderFiles(context.Background(), scanned{objects: []port.ObjectInfo{
		{Key: workspace.FileKey(composed), Tag: "1"},
		{Key: workspace.FileKey(decomposed), Tag: "2"},
	}}, workspace, model.Manifest{})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if len(files) != 1 || files[composed].Tag != "1" || len(refused) != 1 || refused[0] != decomposed {
		t.Errorf("unexpected files %+v, refused %q", files, refused)
	}
}

// A path of the folder too long for a key once in the workspace stays out
// and is named: no publication could hold it.
func TestFolderFilesKeyTooLong(t *testing.T) {
	folder := strings.Repeat("a", 100) + "/notes-abc123"
	workspace := &model.Workspace{ID: "w", Folder: &folder}
	long := strings.Repeat("b", 240) + "/" + strings.Repeat("c", 240) + "/" + strings.Repeat("d", 240) + "/" + strings.Repeat("e", 240) + ".md"

	files, refused, err := folderFiles(context.Background(), scanned{objects: []port.ObjectInfo{
		{Key: workspace.FileKey(long), Tag: "1"},
		{Key: workspace.FileKey("court.md"), Tag: "2"},
	}}, workspace, model.Manifest{})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if len(files) != 1 || len(refused) != 1 || refused[0] != long {
		t.Errorf("unexpected files %+v, refused %q", files, refused)
	}
}

// Whatever the order of the location, the name written composed keeps the
// path.
func TestFolderFilesUnicodeCollisionOrder(t *testing.T) {
	folder := "notes-abc123"
	workspace := &model.Workspace{ID: "w", Folder: &folder}
	composed, decomposed := "café.md", "cafe\u0301.md"

	files, refused, err := folderFiles(context.Background(), scanned{objects: []port.ObjectInfo{
		{Key: workspace.FileKey(decomposed), Tag: "2"},
		{Key: workspace.FileKey(composed), Tag: "1"},
	}}, workspace, model.Manifest{})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if len(files) != 1 || files[composed].Tag != "1" || len(refused) != 1 || refused[0] != decomposed {
		t.Errorf("unexpected files %+v, refused %q", files, refused)
	}
}

// The workspace holds a name decomposed: its twin written composed in the
// folder is named, not handed as another file.
func TestFolderFilesUnicodeTwinOfAHeldName(t *testing.T) {
	folder := "notes-abc123"
	workspace := &model.Workspace{ID: "w", Folder: &folder}
	composed, decomposed := "café.md", "café.md"
	manifest := model.Manifest{decomposed: {SHA256: "x"}}

	for _, order := range [][]string{{composed, decomposed}, {decomposed, composed}} {
		var objects []port.ObjectInfo
		for _, p := range order {
			objects = append(objects, port.ObjectInfo{Key: workspace.FileKey(p), Tag: p})
		}

		files, refused, err := folderFiles(context.Background(), scanned{objects: objects}, workspace, manifest)
		if err != nil {
			t.Fatalf("%+v", err)
		}

		if _, ok := files[decomposed]; !ok || len(files) != 1 || len(refused) != 1 || refused[0] != composed {
			t.Errorf("order %q: unexpected files %+v, refused %q", order, files, refused)
		}
	}
}

// The workspace holds a name composed: its twin written decomposed, listed
// first by the location, does not take its place.
func TestFolderFilesUnicodeTwinOfAHeldComposedName(t *testing.T) {
	folder := "notes-abc123"
	workspace := &model.Workspace{ID: "w", Folder: &folder}
	composed, decomposed := "café.md", "café.md"
	manifest := model.Manifest{composed: {SHA256: "x"}}

	files, refused, err := folderFiles(context.Background(), scanned{objects: []port.ObjectInfo{
		{Key: workspace.FileKey(decomposed), Tag: "décomposé"},
		{Key: workspace.FileKey(composed), Tag: "composé"},
	}}, workspace, manifest)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if files[composed].Tag != "composé" || len(files) != 1 || len(refused) != 1 || refused[0] != decomposed {
		t.Errorf("unexpected files %+v, refused %q", files, refused)
	}
}
