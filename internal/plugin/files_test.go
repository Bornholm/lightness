package plugin_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	pluginadapter "github.com/bornholm/lightness/internal/adapter/plugin"
	"github.com/bornholm/lightness/internal/adapter/secret"
	"github.com/bornholm/lightness/internal/adapter/storage"
	"github.com/bornholm/lightness/internal/adapter/storage/local"
	"github.com/bornholm/lightness/internal/adapter/storage/s3"
	"github.com/bornholm/lightness/internal/adapter/storage/webdav"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/plugin"
	"github.com/johannesboyne/gofakes3"
	"github.com/johannesboyne/gofakes3/backend/s3mem"
	xwebdav "golang.org/x/net/webdav"
)

// methods records the HTTP methods a server receives.
type methods struct {
	mu   sync.Mutex
	seen map[string]int
}

func (m *methods) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.seen[r.Method]++
		m.mu.Unlock()
		next.ServeHTTP(w, r)
	})
}

func (m *methods) reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seen = map[string]int{}
}

func (m *methods) onlyReads(t *testing.T, name string) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()

	for method := range m.seen {
		if method != http.MethodGet && method != http.MethodHead && method != "PROPFIND" {
			t.Errorf("%s received a %s", name, method)
		}
	}
}

// TestInventoryOfEachConnector runs the example plugin over the same files on
// each connector: criterion L-01.
func TestInventoryOfEachConnector(t *testing.T) {
	t.Setenv("LIGHTNESS_TEST_KEY", "access")

	contents := map[string]string{"Devis/été 2026.odt": strings.Repeat("d", 700_000), "Devis/a.md": "abc", "racine.md": "r", "vide.txt": ""}

	dir := t.TempDir()
	backend := s3mem.New()
	if err := backend.CreateBucket("docs"); err != nil {
		t.Fatal(err)
	}
	for name, content := range contents {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	dav, objects := &methods{seen: map[string]int{}}, &methods{seen: map[string]int{}}
	davServer := httptest.NewServer(dav.wrap(&xwebdav.Handler{FileSystem: xwebdav.Dir(dir), LockSystem: xwebdav.NewMemLS()}))
	defer davServer.Close()
	s3Server := httptest.NewServer(objects.wrap(gofakes3.New(backend).Server()))
	defer s3Server.Close()

	endpoint := strings.TrimPrefix(s3Server.URL, "http://")
	seed, err := s3.New(s3.Options{Endpoint: endpoint, Bucket: "docs", Prefix: "partage", AccessKey: "access", SecretKey: "access", Region: "us-east-1"})
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range contents {
		if err := seed.WriteProvisional(context.Background(), name, strings.NewReader(content)); err != nil {
			t.Fatal(err)
		}
	}
	objects.reset()

	missing := filepath.Join(t.TempDir(), "absent")
	locations := []model.ReadLocation{
		{ID: "local", Name: "Disque", Kind: "local-server", Enabled: true, Config: map[string]string{"root": dir}},
		{ID: "webdav", Name: "WebDAV", Kind: "webdav", Enabled: true, Config: map[string]string{"url": davServer.URL}},
		{ID: "s3", Name: "S3", Kind: "s3", Enabled: true, Config: map[string]string{
			"endpoint": endpoint, "bucket": "docs", "prefix": "partage", "region": "us-east-1", "secure": "false",
			"access_key_ref": "env:LIGHTNESS_TEST_KEY", "secret_key_ref": "env:LIGHTNESS_TEST_KEY",
		}},
		{ID: "absent", Name: "Absent", Kind: "local-server", Enabled: true, Config: map[string]string{"root": missing}},
		{ID: "moved", Name: "Déplacé", Kind: "webdav", Enabled: true, Config: map[string]string{"url": davServer.URL + "/parti/"}},
		{ID: "off", Name: "Désactivé", Kind: "local-server", Config: map[string]string{"root": dir}},
	}

	factory := storage.NewFactory(secret.Resolver{}, local.Definition(), s3.Definition(), webdav.Definition())
	sup := plugin.StartInventory(t)

	logs := &strings.Builder{}
	files := pluginadapter.NewFiles(context.Background(), slog.New(slog.NewTextHandler(logs, nil)), factory, locations)
	run := files.Run()
	for _, location := range locations {
		run.Objects = append(run.Objects, plugin.Object{ID: location.ID, Type: "inventory", Name: location.Name, Values: json.RawMessage(`{"include":["**"],"location":"` + location.ID + `"}`)})
	}
	if err := sup.RunJob(context.Background(), "inventory", run); err != nil {
		t.Fatal(err)
	}

	res, err := sup.Invoke(context.Background(), plugin.Call{Tool: "files.inventory", Objects: run.Objects})
	if err != nil {
		t.Fatal(err)
	}

	type count struct {
		Files      int            `json:"files"`
		Bytes      int            `json:"bytes"`
		Extensions map[string]int `json:"extensions"`
	}
	var got struct {
		Locations map[string]count `json:"inventories"`
	}
	if err := json.Unmarshal(res.JSON, &got); err != nil {
		t.Fatal(err)
	}

	want := count{Files: 4, Bytes: 700_004, Extensions: map[string]int{".odt": 1, ".md": 2, ".txt": 1}}
	for _, id := range []string{"local", "webdav", "s3"} {
		if !reflect.DeepEqual(got.Locations[id], want) {
			t.Errorf("%s: %+v", id, got.Locations[id])
		}
	}
	// None of the others may pass for an empty location.
	if len(got.Locations) != 3 {
		t.Errorf("locations = %+v", got.Locations)
	}

	// The administrator learns which ones, and why.
	for _, id := range []string{"location=absent", "location=moved"} {
		if !strings.Contains(logs.String(), id) {
			t.Errorf("no log for %s: %s", id, logs)
		}
	}

	dav.onlyReads(t, "WebDAV")
	objects.onlyReads(t, "S3")
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Errorf("the missing directory was created: %v", err)
	}
}
