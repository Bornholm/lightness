package webdav_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bornholm/lightness/internal/adapter/storage/storagetest"
	"github.com/bornholm/lightness/internal/adapter/storage/webdav"
	"github.com/bornholm/lightness/internal/core/port"
	xwebdav "golang.org/x/net/webdav"
)

// newServer starts a WebDAV server on an empty directory, which it returns
// with the URL of the server.
func newServer(t *testing.T, wrap func(http.Handler) http.Handler) (string, string) {
	t.Helper()

	dir := t.TempDir()

	var handler http.Handler = &xwebdav.Handler{
		FileSystem: xwebdav.Dir(dir),
		LockSystem: xwebdav.NewMemLS(),
	}
	if wrap != nil {
		handler = wrap(handler)
	}

	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	return server.URL, dir
}

func basicAuth(username, password string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			u, p, ok := r.BasicAuth()
			if !ok || u != username || p != password {
				w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
				http.Error(w, "unauthorized", http.StatusUnauthorized)

				return
			}

			next.ServeHTTP(w, r)
		})
	}
}

func TestConnector(t *testing.T) {
	t.Run("at the root of the server", func(t *testing.T) {
		serverURL, _ := newServer(t, nil)

		connector, err := webdav.New(webdav.Options{URL: serverURL})
		if err != nil {
			t.Fatalf("%+v", err)
		}

		storagetest.Run(t, connector)
	})

	t.Run("in a collection that does not exist yet", func(t *testing.T) {
		serverURL, dir := newServer(t, nil)

		connector, err := webdav.New(webdav.Options{URL: serverURL + "/deep/nested%20root/"})
		if err != nil {
			t.Fatalf("%+v", err)
		}

		storagetest.Run(t, connector)

		if _, err := os.Stat(filepath.Join(dir, "deep", "nested root", "ws", "a", "objects", "one")); err != nil {
			t.Errorf("the object is not under the root collection: %v", err)
		}

		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("%+v", err)
		}
		if len(entries) != 1 {
			t.Errorf("something was written outside the root collection: %v", entries)
		}
	})

	t.Run("with Basic authentication", func(t *testing.T) {
		serverURL, _ := newServer(t, basicAuth("lightness", "s3cret"))

		connector, err := webdav.New(webdav.Options{URL: serverURL, Username: "lightness", Password: "s3cret"})
		if err != nil {
			t.Fatalf("%+v", err)
		}

		storagetest.Run(t, connector)

		denied, err := webdav.New(webdav.Options{URL: serverURL, Username: "lightness", Password: "wr0ng-pass"})
		if err != nil {
			t.Fatalf("%+v", err)
		}

		// A refusal must not pass for a missing object, nor leak the password.
		ctx := context.Background()

		_, statErr := denied.Stat(ctx, "ws/a/objects/one")
		_, readErr := denied.Read(ctx, "ws/a/objects/one")
		writeErr := denied.WriteProvisional(ctx, "ws/a/staging/three", strings.NewReader("x"))

		for name, err := range map[string]error{"Stat": statErr, "Read": readErr, "WriteProvisional": writeErr} {
			if err == nil || errors.Is(err, port.ErrNotFound) {
				t.Errorf("%s: expected a plain error, got %v", name, err)

				continue
			}
			if strings.Contains(err.Error(), "wr0ng-pass") {
				t.Errorf("%s: the error holds the password: %v", name, err)
			}
		}
	})
}

func TestStatOfACollectionIsNotFound(t *testing.T) {
	serverURL, _ := newServer(t, nil)

	connector, err := webdav.New(webdav.Options{URL: serverURL})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	ctx := context.Background()

	if err := connector.WriteProvisional(ctx, "ws/a/staging/one", strings.NewReader("x")); err != nil {
		t.Fatalf("%+v", err)
	}

	if _, err := connector.Stat(ctx, "ws/a"); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("Stat: expected ErrNotFound, got %v", err)
	}
	if _, err := connector.Read(ctx, "ws/a"); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("Read: expected ErrNotFound, got %v", err)
	}

	// Delete of a key that names a collection must leave what it holds.
	if err := connector.Delete(ctx, "ws/a"); err != nil {
		t.Fatalf("%+v", err)
	}
	if _, err := connector.Stat(ctx, "ws/a/staging/one"); err != nil {
		t.Errorf("Delete of a collection key removed its members: %v", err)
	}
}

func TestNewRefusesBadURLs(t *testing.T) {
	for _, raw := range []string{"", "not a url", "ftp://host/dav", "/dav", "https://user:hunter2@host/dav", "https://host/dav?x=1", "https://host/a/../b"} {
		_, err := webdav.New(webdav.Options{URL: raw})
		if !errors.Is(err, port.ErrInvalid) {
			t.Errorf("New(%q): expected ErrInvalid, got %v", raw, err)

			continue
		}
		if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("New(%q): the error holds the credentials: %v", raw, err)
		}
	}
}

// A server that keeps getcontentlength to itself: the size comes from a
// HEAD, never -1.
func TestScanWithoutContentLength(t *testing.T) {
	length := regexp.MustCompile(`<D:getcontentlength>[^<]*</D:getcontentlength>`)
	stripped := 0
	serverURL, _ := newServer(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "PROPFIND" {
				next.ServeHTTP(w, r)

				return
			}

			recorder := httptest.NewRecorder()
			next.ServeHTTP(recorder, r)

			for key, values := range recorder.Header() {
				if key != "Content-Length" {
					w.Header()[key] = values
				}
			}
			stripped += len(length.FindAll(recorder.Body.Bytes(), -1))
			w.WriteHeader(recorder.Code)
			_, _ = w.Write(length.ReplaceAll(recorder.Body.Bytes(), nil))
		})
	})

	connector, err := webdav.New(webdav.Options{URL: serverURL})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	ctx := context.Background()

	if err := connector.WriteProvisional(ctx, "dossier/a.md", strings.NewReader("cinq.")); err != nil {
		t.Fatalf("%+v", err)
	}

	objects, err := connector.Scan(ctx, "dossier/")
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if stripped == 0 {
		t.Fatalf("the server still gave getcontentlength: the test proves nothing")
	}

	if len(objects) != 1 || objects[0].Size != 5 {
		t.Fatalf("unexpected objects %+v", objects)
	}
}

// A server that redirects a collection named without its trailing slash:
// DeletePrefix never asks for that form, and still removes the collection.
func TestDeletePrefixOnARedirectingServer(t *testing.T) {
	var dir string
	serverURL, dir := newServer(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasSuffix(r.URL.Path, "/") {
				if info, err := os.Stat(filepath.Join(dir, filepath.FromSlash(r.URL.Path))); err == nil && info.IsDir() {
					http.Redirect(w, r, r.URL.Path+"/", http.StatusMovedPermanently)

					return
				}
			}

			next.ServeHTTP(w, r)
		})
	})

	connector, err := webdav.New(webdav.Options{URL: serverURL})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	ctx := context.Background()

	if err := connector.WriteProvisional(ctx, "dossier/a.md", strings.NewReader("a")); err != nil {
		t.Fatalf("%+v", err)
	}

	if err := connector.DeletePrefix(ctx, "dossier/"); err != nil {
		t.Fatalf("%+v", err)
	}

	if _, err := os.Stat(filepath.Join(dir, "dossier")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the collection survived: %v", err)
	}
}

// A commit onto a collection, even an empty one, fails and keeps it.
func TestCommitOntoACollection(t *testing.T) {
	serverURL, dir := newServer(t, nil)

	connector, err := webdav.New(webdav.Options{URL: serverURL})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if err := os.MkdirAll(filepath.Join(dir, "notes", "doc"), 0o750); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	if err := connector.WriteProvisional(ctx, "staging/x", strings.NewReader("un fichier")); err != nil {
		t.Fatalf("%+v", err)
	}

	if err := connector.Commit(ctx, "staging/x", "notes/doc"); err == nil {
		t.Errorf("the commit replaced a collection")
	}

	if info, err := os.Stat(filepath.Join(dir, "notes", "doc")); err != nil || !info.IsDir() {
		t.Errorf("the collection is gone: %v", err)
	}
}

// A collection another request is creating answers 423: it is asked again.
func TestMkcolWhileLocked(t *testing.T) {
	var locked atomic.Int32
	serverURL, _ := newServer(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "MKCOL" && locked.Add(1) <= 2 {
				w.WriteHeader(http.StatusLocked)

				return
			}

			next.ServeHTTP(w, r)
		})
	})

	connector, err := webdav.New(webdav.Options{URL: serverURL})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if err := connector.WriteProvisional(context.Background(), "dossier/a.md", strings.NewReader("a")); err != nil {
		t.Fatalf("the write failed on a collection locked a moment: %+v", err)
	}

	if locked.Load() < 3 {
		t.Errorf("the locked collection was not asked again: %d MKCOL", locked.Load())
	}
}

// slowListing delays the listings, and counts how many run at once.
func slowListing(delay time.Duration, most *atomic.Int32) func(http.Handler) http.Handler {
	var now atomic.Int32

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "PROPFIND" {
				n := now.Add(1)
				defer now.Add(-1)
				for old := most.Load(); n > old && !most.CompareAndSwap(old, n); old = most.Load() {
				}
				time.Sleep(delay)
			}
			next.ServeHTTP(w, r)
		})
	}
}

// A tree of many collections is read with several requests at once, never more
// than eight.
func TestScan_ManyCollections(t *testing.T) {
	var most atomic.Int32

	const delay = 20 * time.Millisecond

	serverURL, dir := newServer(t, slowListing(delay, &most))
	for i := range 48 {
		sub := filepath.Join(dir, fmt.Sprintf("d%02d", i), "sous")
		if err := os.MkdirAll(sub, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sub, "note.md"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "racine.md"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	connector, err := webdav.New(webdav.Options{URL: serverURL})
	if err != nil {
		t.Fatal(err)
	}

	objects, err := connector.Scan(t.Context(), "")
	if err != nil || len(objects) != 49 || objects[0].Key != "d00/sous/note.md" || objects[48].Key != "racine.md" {
		t.Fatalf("%d objects, %v", len(objects), err)
	}
	if n := most.Load(); n < 2 || n > 8 {
		t.Errorf("%d requests at once", n)
	}

}

// A scan cut short gives what it saw with its error.
func TestScan_Deadline(t *testing.T) {
	serverURL, dir := newServer(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/lent") {
				_, _ = io.Copy(io.Discard, r.Body)
				<-r.Context().Done()

				return
			}
			next.ServeHTTP(w, r)
		})
	})
	if err := os.Mkdir(filepath.Join(dir, "lent"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "racine.md"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	connector, err := webdav.New(webdav.Options{URL: serverURL})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	objects, err := connector.Scan(ctx, "")
	if !errors.Is(err, context.DeadlineExceeded) || len(objects) != 1 || objects[0].Key != "racine.md" {
		t.Errorf("%+v, %v", objects, err)
	}
}
