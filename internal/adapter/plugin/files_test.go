package plugin

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/bornholm/lightness/internal/adapter/storage"
	"github.com/bornholm/lightness/internal/adapter/storage/local"
	"github.com/bornholm/lightness/internal/adapter/storage/s3"
	"github.com/bornholm/lightness/internal/adapter/storage/webdav"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/johannesboyne/gofakes3"
	"github.com/johannesboyne/gofakes3/backend/s3mem"
	xwebdav "golang.org/x/net/webdav"
)

type plainSecrets struct{}

func (plainSecrets) Resolve(_ context.Context, ref string) (string, error) { return ref, nil }

// The patterns go through the factory down to the connector, which opens only
// the folders that may hold a match. S3 has no folders: its list is filtered.
func TestFiles_ListPatterns(t *testing.T) {
	dir := t.TempDir()
	names := []string{"racine.md", "ao/2026/offre.odt", "AO-old/x.md", "Projets/a/devis/d.md", "Projets/a/plans/p.md"}
	for _, name := range names {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var (
		mu    sync.Mutex
		asked []string
	)
	dav := &xwebdav.Handler{FileSystem: xwebdav.Dir(dir), LockSystem: xwebdav.NewMemLS()}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, strings.Trim(r.URL.Path, "/"))
		mu.Unlock()
		dav.ServeHTTP(w, r)
	}))
	defer server.Close()

	backend := s3mem.New()
	if err := backend.CreateBucket("lightness"); err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if _, err := backend.PutObject("lightness", name, nil, strings.NewReader("x"), 1, nil); err != nil {
			t.Fatal(err)
		}
	}
	bucket := httptest.NewServer(gofakes3.New(backend).Server())
	defer bucket.Close()

	files := NewFiles(t.Context(), slog.Default(), storage.NewFactory(plainSecrets{}, local.Definition(), webdav.Definition(), s3.Definition()), []model.ReadLocation{
		{ID: "s3", Kind: s3.Kind, Enabled: true, Config: map[string]string{
			"endpoint": strings.TrimPrefix(bucket.URL, "http://"), "bucket": "lightness", "region": "us-east-1", "secure": "false",
			"access_key": "access", "secret_key": "secret",
		}},
		{ID: "local", Kind: local.Kind, Enabled: true, Config: map[string]string{"root": dir}},
		{ID: "dav", Kind: webdav.Kind, Enabled: true, Config: map[string]string{"url": server.URL}},
	})

	for _, location := range []string{"local", "dav", "s3"} {
		for _, c := range []struct {
			patterns, want []string
		}{
			{nil, []string{"AO-old/x.md", "Projets/a/devis/d.md", "Projets/a/plans/p.md", "ao/2026/offre.odt", "racine.md"}},
			{[]string{"AO/**"}, []string{"ao/2026/offre.odt"}},
			{[]string{"Projets/*/devis/**", "*.md"}, []string{"Projets/a/devis/d.md", "racine.md"}},
		} {
			found, err := files.List(t.Context(), location, c.patterns)
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, file := range found {
				names = append(names, file.Name)
			}
			if !slices.Equal(names, c.want) {
				t.Errorf("%s %v: %v", location, c.patterns, names)
			}
		}
	}

	mu.Lock()
	asked = nil
	mu.Unlock()
	if _, err := files.List(t.Context(), "dav", []string{"AO/**"}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"", "ao", "ao/2026"}; !slices.Equal(asked, want) {
		t.Errorf("folders asked: %q", asked)
	}
}
