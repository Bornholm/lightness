package local_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/bornholm/lightness/internal/adapter/storage/local"
	"github.com/bornholm/lightness/internal/adapter/storage/storagetest"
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
