package definitions

import (
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pkg/errors"

	"github.com/bornholm/lightness/internal/core/model"
)

func writeFile(t *testing.T, name, content string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatalf("%+v", err)
	}

	if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
		t.Fatalf("%+v", err)
	}
}

// The archive of a collection follows its files: a change the size and the
// date of the file hide is seen too, the files are looked at once in a
// while, and a collection that cannot be packed is not packed again until
// it changes.
func TestCollectionArchives(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, CollectionsDir, "maison", "a.txt")
	writeFile(t, file, "un")

	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	archives := &CollectionArchives{Now: func() time.Time { return now }}

	first, err := archives.Archive(root, "maison")
	if err != nil {
		t.Fatalf("%+v", err)
	}

	// Same size, same date: a copy that keeps the date of the file.
	info, _ := os.Stat(file)
	writeFile(t, file, "deux"[:2])

	if err := os.Chtimes(file, info.ModTime(), info.ModTime()); err != nil {
		t.Fatalf("%+v", err)
	}

	// Within the recheck delay, the files are not looked at.
	if again, _ := archives.Archive(root, "maison"); again.SHA256 != first.SHA256 {
		t.Errorf("the files were looked at again before the delay")
	}

	now = now.Add(DefaultArchiveRecheck)

	changed, err := archives.Archive(root, "maison")
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if changed.SHA256 == first.SHA256 {
		t.Errorf("a change hidden by the size and the date was not seen")
	}

	// Too large once packed: refused, and remembered until a file changes.
	// Bytes gzip cannot shrink, from a xorshift generator.
	big := make([]byte, model.MaxShellModuleBytes+1)
	x := uint64(88172645463325252)

	for i := range big {
		x ^= x << 13
		x ^= x >> 7
		x ^= x << 17
		big[i] = byte(x)
	}

	writeFile(t, filepath.Join(root, CollectionsDir, "lourde", "data.bin"), string(big))

	if _, err := archives.Archive(root, "lourde"); !errors.Is(err, ErrCollectionArchiveTooLarge) {
		t.Fatalf("a collection past the bound was packed: %v", err)
	}

	now = now.Add(DefaultArchiveRecheck)
	state := archives.entry(root + "\x00lourde")

	if state.fingerprint == "" || !errors.Is(state.err, ErrCollectionArchiveTooLarge) {
		t.Errorf("the refusal is not remembered: %+v", state)
	}

	// A file that cannot be read fails the archive, rather than leaving
	// the file out.
	if os.Getuid() != 0 {
		secret := filepath.Join(root, CollectionsDir, "maison", "cache")
		writeFile(t, filepath.Join(secret, "b.txt"), "b")

		if err := os.Chmod(secret, 0o000); err != nil {
			t.Fatalf("%+v", err)
		}

		t.Cleanup(func() { _ = os.Chmod(secret, 0o755) })
		now = now.Add(DefaultArchiveRecheck)

		if archive, err := archives.Archive(root, "maison"); err == nil {
			t.Errorf("a directory that cannot be read was left out of the archive: %s", archive.SHA256)
		}
	}

	// A collection that left the directory is forgotten.
	if err := os.RemoveAll(filepath.Join(root, CollectionsDir, "lourde")); err != nil {
		t.Fatalf("%+v", err)
	}

	now = now.Add(DefaultArchiveRecheck)

	if _, err := archives.Archive(root, "lourde"); !errors.Is(err, ErrCollectionNotFound) {
		t.Errorf("a removed collection answered %v", err)
	}

	if _, kept := archives.entries[root+"\x00lourde"]; kept {
		t.Errorf("a removed collection is still kept")
	}
}

// The size of an archive once unpacked counts the whole tar, directory
// headers and long names included, and Retain drops the archives of the
// collections no longer named.
func TestCollectionArchiveSize(t *testing.T) {
	root := t.TempDir()
	deep := filepath.Join(root, CollectionsDir, "maison", strings.Repeat("d", 120), "a", "b", "c", strings.Repeat("n", 150)+".txt")
	writeFile(t, deep, "x")

	archives := &CollectionArchives{Recheck: -1}

	archive, err := archives.Archive(root, "maison")
	if err != nil {
		t.Fatalf("%+v", err)
	}

	reader, err := gzip.NewReader(bytes.NewReader(archive.Data))
	if err != nil {
		t.Fatalf("%+v", err)
	}

	tarred, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if archive.Unpacked != int64(len(tarred)) {
		t.Errorf("unpacked size %d, the tar holds %d bytes", archive.Unpacked, len(tarred))
	}

	// One file: what only the files count would give.
	if archive.Unpacked <= 512+512 {
		t.Errorf("the directories and the long names are not counted: %d", archive.Unpacked)
	}

	writeFile(t, filepath.Join(root, CollectionsDir, "autre", "a.txt"), "a")

	if _, err := archives.Archive(root, "autre"); err != nil {
		t.Fatalf("%+v", err)
	}

	archives.Retain(root, []string{"autre"})

	if _, kept := archives.entries[root+"\x00maison"]; kept {
		t.Errorf("an archive no longer named is still kept")
	}

	if _, kept := archives.entries[root+"\x00autre"]; !kept {
		t.Errorf("an archive still named was dropped")
	}
}
