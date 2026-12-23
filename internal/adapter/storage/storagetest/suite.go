// Package storagetest is the conformance suite every storage connector
// passes, built-in or not.
package storagetest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/bornholm/lightness/internal/core/port"
)

// Run checks a connector against the contract of port.Connector. The
// connector must be empty.
func Run(t *testing.T, connector port.Connector) {
	t.Helper()

	ctx := context.Background()

	read := func(t *testing.T, key string) string {
		t.Helper()

		reader, err := connector.Read(ctx, key)
		if err != nil {
			t.Fatalf("read %s: %+v", key, err)
		}
		defer reader.Close()

		data, err := io.ReadAll(reader)
		if err != nil {
			t.Fatalf("read %s: %+v", key, err)
		}

		return string(data)
	}

	write := func(t *testing.T, key, content string) {
		t.Helper()

		if err := connector.WriteProvisional(ctx, key, strings.NewReader(content)); err != nil {
			t.Fatalf("write %s: %+v", key, err)
		}
	}

	t.Run("missing objects are ErrNotFound", func(t *testing.T) {
		if _, err := connector.Read(ctx, "ws/a/objects/nope"); !errors.Is(err, port.ErrNotFound) {
			t.Errorf("Read: expected ErrNotFound, got %v", err)
		}
		if _, err := connector.Stat(ctx, "ws/a/objects/nope"); !errors.Is(err, port.ErrNotFound) {
			t.Errorf("Stat: expected ErrNotFound, got %v", err)
		}
		if err := connector.Commit(ctx, "ws/a/staging/nope", "ws/a/objects/nope"); !errors.Is(err, port.ErrNotFound) {
			t.Errorf("Commit: expected ErrNotFound, got %v", err)
		}
		if err := connector.Delete(ctx, "ws/a/objects/nope"); err != nil {
			t.Errorf("Delete of a missing object must succeed, got %v", err)
		}
		if err := connector.DeletePrefix(ctx, "ws/nope/"); err != nil {
			t.Errorf("DeletePrefix of a missing prefix must succeed, got %v", err)
		}
	})

	t.Run("a provisional write is invisible until committed", func(t *testing.T) {
		write(t, "ws/a/staging/one", "content one")

		if _, err := connector.Stat(ctx, "ws/a/objects/one"); !errors.Is(err, port.ErrNotFound) {
			t.Fatalf("the final key exists before Commit: %v", err)
		}

		if err := connector.Commit(ctx, "ws/a/staging/one", "ws/a/objects/one"); err != nil {
			t.Fatalf("%+v", err)
		}

		if got := read(t, "ws/a/objects/one"); got != "content one" {
			t.Errorf("unexpected content %q", got)
		}

		size, err := connector.Stat(ctx, "ws/a/objects/one")
		if err != nil || size != int64(len("content one")) {
			t.Errorf("unexpected Stat: %d, %v", size, err)
		}

		if _, err := connector.Stat(ctx, "ws/a/staging/one"); !errors.Is(err, port.ErrNotFound) {
			t.Errorf("the provisional object outlived its Commit: %v", err)
		}
	})

	t.Run("Commit is idempotent", func(t *testing.T) {
		if err := connector.Commit(ctx, "ws/a/staging/one", "ws/a/objects/one"); err != nil {
			t.Errorf("replaying a Commit must succeed, got %v", err)
		}
		if got := read(t, "ws/a/objects/one"); got != "content one" {
			t.Errorf("a replayed Commit changed the object: %q", got)
		}
	})

	t.Run("a provisional write replaces the previous one", func(t *testing.T) {
		write(t, "ws/a/staging/two", "first")
		write(t, "ws/a/staging/two", "second")

		if got := read(t, "ws/a/staging/two"); got != "second" {
			t.Errorf("unexpected content %q", got)
		}
	})

	t.Run("binary and empty contents round-trip", func(t *testing.T) {
		binary := make([]byte, 70_000)
		for i := range binary {
			binary[i] = byte(i * 31)
		}

		if err := connector.WriteProvisional(ctx, "ws/a/staging/bin", bytes.NewReader(binary)); err != nil {
			t.Fatalf("%+v", err)
		}
		if got := read(t, "ws/a/staging/bin"); got != string(binary) {
			t.Errorf("binary content was altered")
		}

		write(t, "ws/a/staging/empty", "")
		if got := read(t, "ws/a/staging/empty"); got != "" {
			t.Errorf("expected an empty object, got %d bytes", len(got))
		}
	})

	t.Run("List is sorted and bounded by its prefix", func(t *testing.T) {
		write(t, "ws/b/staging/x", "x")
		write(t, "ws/bb/staging/y", "y")

		keys, err := connector.List(ctx, "ws/a/")
		if err != nil {
			t.Fatalf("%+v", err)
		}

		want := []string{"ws/a/objects/one", "ws/a/staging/bin", "ws/a/staging/empty", "ws/a/staging/two"}
		if strings.Join(keys, ",") != strings.Join(want, ",") {
			t.Errorf("unexpected keys %v", keys)
		}

		// "ws/b/" must not match "ws/bb/".
		keys, err = connector.List(ctx, "ws/b/")
		if err != nil {
			t.Fatalf("%+v", err)
		}
		if len(keys) != 1 || keys[0] != "ws/b/staging/x" {
			t.Errorf("unexpected keys %v", keys)
		}
	})

	t.Run("real file names round-trip", func(t *testing.T) {
		names := []string{"ws/n/notes/réunion du 3.md", "ws/n/Été 2026/€ & co (1).txt", "ws/n/emoji 🎉.md", "ws/n/.lightness/objects/abc", "ws/n/100%.md", "ws/n/a+b=c?#.md"}

		for i, key := range names {
			write(t, "ws/n/.lightness/staging/"+string(rune('a'+i)), key)

			if err := connector.Commit(ctx, "ws/n/.lightness/staging/"+string(rune('a'+i)), key); err != nil {
				t.Fatalf("commit %q: %+v", key, err)
			}

			if got := read(t, key); got != key {
				t.Errorf("read %q: unexpected content %q", key, got)
			}
		}

		keys, err := connector.List(ctx, "ws/n/")
		if err != nil {
			t.Fatalf("%+v", err)
		}

		want := append([]string{}, names...)
		sort.Strings(want)
		if strings.Join(keys, "|") != strings.Join(want, "|") {
			t.Errorf("unexpected keys\n got %q\nwant %q", keys, want)
		}

		if err := connector.DeletePrefix(ctx, "ws/n/"); err != nil {
			t.Fatalf("%+v", err)
		}
	})

	t.Run("Scan gives sizes and a tag that follows the content", func(t *testing.T) {
		write(t, "ws/s/staging/x", "one")
		if err := connector.Commit(ctx, "ws/s/staging/x", "ws/s/doc à lire.md"); err != nil {
			t.Fatalf("%+v", err)
		}

		first, err := connector.Scan(ctx, "ws/s/")
		if err != nil || len(first) != 1 {
			t.Fatalf("unexpected scan %v, %+v", first, err)
		}
		if first[0].Key != "ws/s/doc à lire.md" || first[0].Size != 3 || first[0].Tag == "" {
			t.Errorf("unexpected object %+v", first[0])
		}

		again, err := connector.Scan(ctx, "ws/s/")
		if err != nil || len(again) != 1 || again[0].Tag != first[0].Tag {
			t.Errorf("the tag moved without a change: %+v then %+v", first, again)
		}

		// A new content, even of the same size, changes the tag. The local
		// disk dates to the nanosecond, so a short pause is enough.
		time.Sleep(20 * time.Millisecond)
		write(t, "ws/s/staging/x", "two")
		if err := connector.Commit(ctx, "ws/s/staging/x", "ws/s/doc à lire.md"); err != nil {
			t.Fatalf("%+v", err)
		}

		changed, err := connector.Scan(ctx, "ws/s/")
		if err != nil || len(changed) != 1 || changed[0].Tag == first[0].Tag {
			t.Errorf("the tag did not follow the content: %+v then %+v", first, changed)
		}

		if err := connector.DeletePrefix(ctx, "ws/s/"); err != nil {
			t.Fatalf("%+v", err)
		}
	})

	t.Run("Scan of the whole root", func(t *testing.T) {
		all, err := connector.Scan(ctx, "")
		if err != nil {
			t.Fatalf("%+v", err)
		}

		// The same as the scan of the only directory there is.
		under, err := connector.Scan(ctx, "ws/")
		if err != nil || len(all) == 0 || !slices.Equal(all, under) {
			t.Errorf("the root holds %+v, its directory %+v, %v", all, under, err)
		}

		// A removal never takes the whole root.
		if err := connector.DeletePrefix(ctx, ""); !errors.Is(err, port.ErrInvalid) {
			t.Errorf("DeletePrefix of the root: expected ErrInvalid, got %v", err)
		}
	})

	t.Run("Delete and DeletePrefix", func(t *testing.T) {
		if err := connector.Delete(ctx, "ws/a/staging/two"); err != nil {
			t.Fatalf("%+v", err)
		}
		if _, err := connector.Stat(ctx, "ws/a/staging/two"); !errors.Is(err, port.ErrNotFound) {
			t.Errorf("the object survived Delete: %v", err)
		}

		if err := connector.DeletePrefix(ctx, "ws/b/"); err != nil {
			t.Fatalf("%+v", err)
		}

		keys, _ := connector.List(ctx, "ws/b/")
		if len(keys) != 0 {
			t.Errorf("objects survived DeletePrefix: %v", keys)
		}

		// The sibling prefix is untouched.
		if got := read(t, "ws/bb/staging/y"); got != "y" {
			t.Errorf("DeletePrefix reached a sibling prefix")
		}

		// A file named like the prefix is not under it.
		write(t, "ws/c/a.md", "fichier")
		if err := connector.DeletePrefix(ctx, "ws/c/a.md/"); err != nil {
			t.Fatalf("%+v", err)
		}
		if got := read(t, "ws/c/a.md"); got != "fichier" {
			t.Errorf("DeletePrefix removed a file named like the prefix")
		}
	})

	t.Run("keys that leave the root are refused", func(t *testing.T) {
		for _, key := range []string{"", "/abs", "../escape", "ws/../../escape", "ws//double", "ws/./x", "ws/a\\b", "ws/a\x00b", "ws/a\nb", "ws/\xff"} {
			if err := connector.WriteProvisional(ctx, key, strings.NewReader("x")); !errors.Is(err, port.ErrInvalid) {
				t.Errorf("WriteProvisional(%q): expected ErrInvalid, got %v", key, err)
			}
			if _, err := connector.Read(ctx, key); !errors.Is(err, port.ErrInvalid) {
				t.Errorf("Read(%q): expected ErrInvalid, got %v", key, err)
			}
		}

		if err := connector.DeletePrefix(ctx, "ws/a"); !errors.Is(err, port.ErrInvalid) {
			t.Errorf("DeletePrefix without a trailing slash: expected ErrInvalid, got %v", err)
		}
	})
}
