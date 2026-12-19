package http_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/bornholm/lightness/internal/core/model"
	httpserver "github.com/bornholm/lightness/internal/http"
	"github.com/bornholm/lightness/internal/testkit"
)

// A module may read the collections of a kind: the shell mounts each one
// the user may read below a directory of the module, from an archive the
// page fetches by its digest.
func TestModuleCollections(t *testing.T) {
	dir := t.TempDir()
	a := newAgentApp(t, 8000, func(opts *httpserver.Options) {
		opts.Definitions.Dir = dir
		// The files are looked at again on every session.
		opts.Definitions.Archives.Recheck = -1
	})
	admin := a.Login(testkit.Verified(testkit.AdminEmail))

	module := filepath.Join(dir, "modules", "amatl")
	writeDefinition(t, filepath.Join(module, "module.yaml"), "description: Rendu de documents\ncollections:\n  kind: amatl\n  path: /usr/share/amatl\n")

	if err := os.WriteFile(filepath.Join(module, "module.wasm"), wasmModule(wasi, "_start"), 0o644); err != nil {
		t.Fatalf("%+v", err)
	}

	collections := filepath.Join(dir, "collections")
	writeDefinition(t, filepath.Join(collections, "cadoles.yaml"), "name: Cadoles\nkind: amatl\n")
	writeDefinition(t, filepath.Join(collections, "cadoles", "layouts", "booklet.html"), "<html>{{ .Body }}</html>")
	writeDefinition(t, filepath.Join(collections, "cadoles", "README.md"), "# Cadoles")
	writeDefinition(t, filepath.Join(collections, "cadoles", ".git", "config"), "[core]")
	writeDefinition(t, filepath.Join(collections, "interne.yaml"), "kind: amatl\n")
	writeDefinition(t, filepath.Join(collections, "interne", "a.html"), "interne")
	writeDefinition(t, filepath.Join(collections, "chartes.yaml"), "kind: design\n")
	writeDefinition(t, filepath.Join(collections, "chartes", "DESIGN.md"), "# Charte")

	if res := admin.Form("/admin/definitions/sync", nil); res.Request.URL.Query().Get("kind") != "ok" {
		t.Fatalf("the synchronization was refused: %s", res.Request.URL)
	}

	admin.Form("/admin/modules/enable", url.Values{"name": {"amatl"}})

	for _, key := range []string{"cadoles", "chartes"} {
		admin.Form("/admin/definitions/collection/enable", url.Values{"key": {key}})
	}

	a.PublishPolicy("analyst", model.PolicyDocument{
		Storages: model.ListRule{Allow: []string{a.storage.ID}}, Models: model.ListRule{Allow: []string{a.modelID}},
		Tools: model.ListRule{Allow: allTools}, ShellCommands: model.ListRule{Allow: []string{model.Wildcard}}, Collections: model.ListRule{Allow: []string{model.Wildcard}},
	})

	type mounted struct {
		Key, Path, SHA256, URL string
	}

	session := func() []mounted {
		t.Helper()

		var out struct {
			Modules []struct {
				Name        string    `json:"name"`
				Collections []mounted `json:"collections"`
			} `json:"shell_modules"`
		}

		if status := a.client.JSON(http.MethodGet, "/api/workspaces/"+a.ws+"/session?holder=tab", nil, &out); status != http.StatusOK {
			t.Fatalf("the session answered %d", status)
		}

		if len(out.Modules) != 1 || out.Modules[0].Name != "amatl" {
			t.Fatalf("unexpected modules: %+v", out.Modules)
		}

		return out.Modules[0].Collections
	}

	// Only a collection of the kind, turned on, is mounted: "interne" is
	// off, and "chartes" of another kind.
	listed := session()
	if len(listed) != 1 || listed[0].Key != "cadoles" || listed[0].Path != "/usr/share/amatl/cadoles" {
		t.Fatalf("unexpected collections: %+v", listed)
	}

	status, archive := a.client.Raw(http.MethodGet, listed[0].URL, nil)
	if status != http.StatusOK {
		t.Fatalf("%s answered %d", listed[0].URL, status)
	}

	if names := tarNames(t, archive); !slices.Equal(names, []string{"README.md", "layouts/", "layouts/booklet.html"}) {
		t.Errorf("unexpected files in the archive: %v", names)
	}

	// The same files give the same archive.
	if again := session(); again[0].SHA256 != listed[0].SHA256 {
		t.Errorf("the digest changed with nothing changed: %s, then %s", listed[0].SHA256, again[0].SHA256)
	}

	// Nobody signed out, and no other address, gets it.
	if res := a.NewClient().Do(http.MethodGet, listed[0].URL, "", nil); res.StatusCode == http.StatusOK {
		t.Errorf("the archive answered %d to nobody", res.StatusCode)
	}

	for _, address := range []string{
		"/api/workspaces/" + a.ws + "/shell-collections/chartes/" + listed[0].SHA256,
		"/api/workspaces/" + a.ws + "/shell-collections/interne/" + listed[0].SHA256,
		"/api/workspaces/" + a.ws + "/shell-collections/cadoles/0000",
	} {
		if status, _ := a.client.Raw(http.MethodGet, address, nil); status != http.StatusNotFound {
			t.Errorf("%s answered %d", address, status)
		}
	}

	// A file that changes changes the digest, and the old address is gone.
	writeDefinition(t, filepath.Join(collections, "cadoles", "README.md"), "# Cadoles, deuxième")

	changed := session()
	if changed[0].SHA256 == listed[0].SHA256 {
		t.Fatalf("the digest did not follow the files")
	}

	if status, _ := a.client.Raw(http.MethodGet, listed[0].URL, nil); status != http.StatusNotFound {
		t.Errorf("the old archive answered %d", status)
	}

	// A role whose policy does not name the collection does not mount it.
	a.PublishPolicy("analyst", model.PolicyDocument{
		Storages: model.ListRule{Allow: []string{a.storage.ID}}, Models: model.ListRule{Allow: []string{a.modelID}},
		Tools: model.ListRule{Allow: allTools}, ShellCommands: model.ListRule{Allow: []string{model.Wildcard}}, Collections: model.ListRule{Allow: []string{"chartes"}},
	})

	if listed := session(); len(listed) != 0 {
		t.Errorf("a collection the role may not read is mounted: %+v", listed)
	}

	if status, _ := a.client.Raw(http.MethodGet, changed[0].URL, nil); status != http.StatusNotFound {
		t.Errorf("a collection the role may not read answered %d", status)
	}
}

func tarNames(t *testing.T, archive []byte) []string {
	t.Helper()

	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatalf("%+v", err)
	}

	var names []string

	reader := tar.NewReader(gz)

	for {
		header, err := reader.Next()
		if err == io.EOF {
			return names
		}

		if err != nil {
			t.Fatalf("%+v", err)
		}

		names = append(names, header.Name)
	}
}
