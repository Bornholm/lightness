package local_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/bornholm/lightness/internal/adapter/storage/local"
	"github.com/bornholm/lightness/internal/adapter/storage/storagetest"
	"github.com/bornholm/lightness/internal/core/port"
)

func TestConformance(t *testing.T) {
	connector, err := local.New(t.TempDir())
	if err != nil {
		t.Fatalf("%+v", err)
	}

	storagetest.Run(t, connector)
}

// A link in the root is not an object: Scan leaves it out, so nothing
// reads through it outside the root.
func TestScanLeavesLinksOut(t *testing.T) {
	root := t.TempDir()

	connector, err := local.New(root)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("hors de la racine"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(filepath.Join(root, "dossier"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(root, "dossier", "lien.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "dossier", "vrai.md"), []byte("vrai"), 0o600); err != nil {
		t.Fatal(err)
	}

	objects, err := connector.Scan(context.Background(), "dossier/")
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if len(objects) != 1 || objects[0].Key != "dossier/vrai.md" {
		t.Errorf("unexpected objects %+v", objects)
	}
}

// A linked directory that leads out of the root is followed by nothing:
// no read, no write, no removal reaches what it points to.
func TestLinkedDirectoryStaysOutside(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()

	connector, err := local.New(root)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if err := os.WriteFile(filepath.Join(outside, "a.md"), []byte("dehors"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "notes")); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()

	if _, err := connector.Read(ctx, "notes/a.md"); err == nil {
		t.Errorf("a read went through the link")
	}
	if err := connector.WriteProvisional(ctx, "notes/b.md", strings.NewReader("x")); err == nil {
		t.Errorf("a write went through the link")
	}
	if err := connector.Delete(ctx, "notes/a.md"); err == nil {
		t.Errorf("a removal went through the link")
	}
	if objects, err := connector.Scan(ctx, "notes/"); err == nil && len(objects) != 0 {
		t.Errorf("a scan went through the link: %+v", objects)
	}

	if got, err := os.ReadFile(filepath.Join(outside, "a.md")); err != nil || string(got) != "dehors" {
		t.Errorf("the file outside changed: %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(outside, "b.md")); err == nil {
		t.Errorf("a file was written outside")
	}
}

// A file named like a prefix is not under it.
func TestScanOfAFileNamedLikeThePrefix(t *testing.T) {
	root := t.TempDir()

	connector, err := local.New(root)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if err := os.WriteFile(filepath.Join(root, "notes"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	objects, err := connector.Scan(context.Background(), "notes/")
	if err != nil || len(objects) != 0 {
		t.Errorf("unexpected objects %+v, %v", objects, err)
	}
}

// A commit onto an empty directory fails: the directory stays, even empty.
func TestCommitOntoAnEmptyDirectory(t *testing.T) {
	root := t.TempDir()

	connector, err := local.New(root)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if err := os.MkdirAll(filepath.Join(root, "notes", "doc"), 0o750); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	if err := connector.WriteProvisional(ctx, "staging/x", strings.NewReader("un fichier")); err != nil {
		t.Fatalf("%+v", err)
	}

	if err := connector.Commit(ctx, "staging/x", "notes/doc"); err == nil {
		t.Errorf("the commit replaced a directory")
	}

	if info, err := os.Stat(filepath.Join(root, "notes", "doc")); err != nil || !info.IsDir() {
		t.Errorf("the directory is gone: %v", err)
	}
}

// A prefix that is a link to a directory of the root gives nothing.
func TestScanOfALinkedPrefixInsideTheRoot(t *testing.T) {
	root := t.TempDir()

	connector, err := local.New(root)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if err := os.MkdirAll(filepath.Join(root, "cible"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "cible", "a.md"), []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("cible", filepath.Join(root, "notes")); err != nil {
		t.Fatal(err)
	}

	objects, err := connector.Scan(context.Background(), "notes/")
	if err != nil || len(objects) != 0 {
		t.Errorf("unexpected objects %+v, %v", objects, err)
	}
}

// A location to read does not create its directory, and a missing one is an
// error: it must not pass for an empty one.
func TestReaderCreatesNothing(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent")

	reader, err := local.NewReader(missing)
	if err != nil {
		t.Fatalf("%+v", err)
	}
	if objects, err := reader.Scan(context.Background(), ""); err == nil {
		t.Errorf("a missing root was listed: %v", objects)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Errorf("the root was created: %v", err)
	}

	if _, err := local.NewReader("relatif"); err == nil {
		t.Error("a relative root was accepted")
	}
}

// Nobody writes to the pipe: opening it would never return.
func TestReadOfAPipeIsNotFound(t *testing.T) {
	root := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(root, "tube"), 0o600); err != nil {
		t.Skip(err)
	}
	if err := os.Mkdir(filepath.Join(root, "dossier"), 0o755); err != nil {
		t.Fatal(err)
	}

	reader, err := local.NewReader(root)
	if err != nil {
		t.Fatalf("%+v", err)
	}
	for _, key := range []string{"tube", "dossier"} {
		if _, err := reader.Read(context.Background(), key); !errors.Is(err, port.ErrNotFound) {
			t.Errorf("%s: %v", key, err)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := reader.Scan(ctx, ""); !errors.Is(err, context.Canceled) {
		t.Errorf("a canceled scan: %v", err)
	}
}

// A walk cut short gives what it saw with its error.
func TestWalk_Deadline(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "b"), 0o750); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.md", "b/c.md"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	connector, err := local.New(root)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()

	objects, err := connector.Walk(ctx, func(string) bool {
		<-ctx.Done()

		return true
	})
	if !errors.Is(err, context.DeadlineExceeded) || len(objects) != 1 || objects[0].Key != "a.md" {
		t.Errorf("%+v, %v", objects, err)
	}
}
