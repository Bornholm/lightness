package service

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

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
	}}, workspace)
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
	got := conflictPath("dossier/"+long, "Nextcloud", func(string) bool { return true })

	name := strings.TrimPrefix(got, "dossier/")
	if len(name) > 255 || !strings.HasSuffix(name, " (Nextcloud).md") || !utf8.ValidString(name) {
		t.Errorf("unexpected name %q (%d bytes)", name, len(name))
	}
}

// An "extension" too long for the suffix ends neither in a loop nor past
// 255 bytes.
func TestConflictPathLongExtension(t *testing.T) {
	name := "a." + strings.Repeat("x", 250)
	got := conflictPath(name, strings.Repeat("N", 60), func(string) bool { return true })

	if len(got) > 255 || !strings.HasSuffix(got, ")") {
		t.Errorf("unexpected name %q (%d bytes)", got, len(got))
	}
}
