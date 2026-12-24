package plugin

import (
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
	"github.com/bornholm/lightness/internal/adapter/storage/webdav"
	"github.com/bornholm/lightness/internal/core/model"
	xwebdav "golang.org/x/net/webdav"
)

// The patterns go through the factory down to the connector, which opens only
// the folders that may hold a match.
func TestFiles_ListPatterns(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"racine.md", "ao/2026/offre.odt", "AO-old/x.md", "Projets/a/devis/d.md", "Projets/a/plans/p.md"} {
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

	files := NewFiles(t.Context(), slog.Default(), storage.NewFactory(nil, local.Definition(), webdav.Definition()), []model.ReadLocation{
		{ID: "local", Kind: local.Kind, Enabled: true, Config: map[string]string{"root": dir}},
		{ID: "dav", Kind: webdav.Kind, Enabled: true, Config: map[string]string{"url": server.URL}},
	})

	for _, location := range []string{"local", "dav"} {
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
