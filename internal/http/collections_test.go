package http_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bornholm/lightness/internal/core/model"
	httpserver "github.com/bornholm/lightness/internal/http"
	"github.com/bornholm/lightness/internal/testkit"
)

// A collection is a directory of the definitions the extensions read as it
// is. It is read once an administrator turned it on, by a role whose policy
// allows it, when an extension with the capability is active.
func TestCollections(t *testing.T) {
	dir := t.TempDir()
	a := newAgentApp(t, 8000, func(opts *httpserver.Options) { opts.Definitions.Dir = dir })
	admin := a.Login(testkit.Verified(testkit.AdminEmail))

	outside := filepath.Join(t.TempDir(), "secret.txt")
	writeDefinition(t, outside, "hors du dossier")

	base := filepath.Join(dir, "collections", "chartes")
	writeDefinition(t, filepath.Join(dir, "collections", "chartes.yaml"), "name: Chartes\ndescription: Les chartes graphiques.\nkind: design\n")
	writeDefinition(t, filepath.Join(base, "maison", "DESIGN.md"), "# Maison")
	writeDefinition(t, filepath.Join(base, "maison", "logo.bin"), "\xff\xfe\x00")
	writeDefinition(t, filepath.Join(base, "vide.txt"), "")
	writeDefinition(t, filepath.Join(base, ".git", "config"), "[core]")
	writeDefinition(t, filepath.Join(dir, "collections", "autre", "note.md"), "autre")

	// Links: to a file outside, to what git keeps, to a directory inside.
	for target, link := range map[string]string{outside: "lien.txt", ".git": "depot", "maison": "alias"} {
		if err := os.Symlink(target, filepath.Join(base, link)); err != nil {
			t.Fatalf("%+v", err)
		}
	}

	if res := admin.Form("/admin/definitions/sync", nil); res.Request.URL.Query().Get("kind") != "ok" {
		t.Fatalf("the synchronization was refused: %s", res.Request.URL)
	}

	type listing struct {
		Collections []struct {
			Key, Name, Description, Kind string
		} `json:"collections"`
	}

	api := "/api/workspaces/" + a.ws + "/collections"

	list := func() (int, listing) {
		t.Helper()

		var out listing

		return a.client.JSON(http.MethodGet, api, nil, &out), out
	}

	policy := func(collections model.ListRule, extensions ...string) {
		a.PublishPolicy("analyst", model.PolicyDocument{
			Storages: model.ListRule{Allow: []string{a.storage.ID}}, Models: model.ListRule{Allow: []string{a.modelID}},
			Tools: model.ListRule{Allow: allTools}, Extensions: model.ListRule{Allow: extensions}, Collections: collections,
		})
	}

	// Without an extension that reads collections, nobody does.
	policy(model.ListRule{Allow: []string{model.Wildcard}})

	if status, _ := list(); status != http.StatusForbidden {
		t.Errorf("the collections answered %d without an extension", status)
	}

	manifest := htmlManifest("viewers", "collections.read")
	extension := a.install(pack(t, manifest, nil))

	// A new collection is turned off: the policy alone does not open it.
	policy(model.ListRule{Allow: []string{model.Wildcard}}, extension.ID)

	if status, out := list(); status != http.StatusOK || len(out.Collections) != 0 {
		t.Fatalf("collections nobody turned on are listed: %d %+v", status, out)
	}

	if _, page := admin.Raw(http.MethodGet, "/admin/collections", nil); !strings.Contains(string(page), "Les chartes graphiques.") || !strings.Contains(string(page), "Activer Chartes") {
		t.Errorf("the administration does not list the collection")
	}

	admin.Form("/admin/definitions/collection/enable", map[string][]string{"key": {"chartes"}})
	admin.Form("/admin/definitions/collection/enable", map[string][]string{"key": {"autre"}})

	// The policy of the role names the collections it reads.
	policy(model.ListRule{}, extension.ID)

	if _, out := list(); len(out.Collections) != 0 {
		t.Errorf("a role without the collection reads it: %+v", out)
	}

	policy(model.ListRule{Allow: []string{"chartes"}}, extension.ID)

	_, out := list()
	if len(out.Collections) != 1 || out.Collections[0].Key != "chartes" || out.Collections[0].Name != "Chartes" || out.Collections[0].Kind != "design" {
		t.Fatalf("unexpected collections: %+v", out)
	}

	var files struct {
		Files []struct {
			Path string
			Size int64
		} `json:"files"`
		Truncated bool `json:"truncated"`
	}

	if status := a.client.JSON(http.MethodGet, api+"/chartes/files", nil, &files); status != http.StatusOK {
		t.Fatalf("the files answered %d", status)
	}

	var paths []string
	for _, file := range files.Files {
		paths = append(paths, file.Path)
	}

	// Neither what git keeps, nor the link.
	if got := strings.Join(paths, " "); got != "maison/DESIGN.md maison/logo.bin vide.txt" {
		t.Errorf("unexpected files: %s", got)
	}

	var read struct {
		Files []struct {
			Path, Text, Base64, Error string
			Empty                     bool
		} `json:"files"`
	}

	asked := []string{
		"maison/DESIGN.md", "maison/logo.bin", "vide.txt", "absent.md", "lien.txt", ".git/config", "depot/config", "alias/DESIGN.md",
		"maison/DESIGN.md/x", "maison", "../chartes.yaml", "../autre/note.md", "/etc/hostname",
	}
	if status := a.client.JSON(http.MethodPost, api+"/chartes/read", map[string]any{"paths": asked}, &read); status != http.StatusOK || len(read.Files) != len(asked) {
		t.Fatalf("the read answered %d: %+v", status, read)
	}

	if read.Files[0].Text != "# Maison" || read.Files[1].Base64 != "//4A" || !read.Files[2].Empty {
		t.Errorf("unexpected contents: %+v", read.Files[:3])
	}

	for _, file := range read.Files[3:] {
		if file.Error != "not_found" || file.Text != "" || file.Base64 != "" {
			t.Errorf("%s was served: %+v", file.Path, file)
		}
	}

	// A collection the role may not read does not exist, nor does one
	// that is not there.
	for _, key := range []string{"autre", "absente", "..", "Chartes"} {
		if status, _ := a.client.Raw(http.MethodGet, api+"/"+key+"/files", nil); status != http.StatusNotFound {
			t.Errorf("the files of %q answered %d", key, status)
		}
	}

	// Another person does not read through a workspace that is not theirs.
	other := a.Login(testkit.Verified("bob@exemple.fr"))
	if status, _ := other.Raw(http.MethodGet, api, nil); status == http.StatusOK {
		t.Errorf("someone else lists the collections of the workspace")
	}

	// A file changed in the directory is served as it is now.
	writeDefinition(t, filepath.Join(base, "maison", "DESIGN.md"), "# Maison, revue")

	read.Files = nil

	if a.client.JSON(http.MethodPost, api+"/chartes/read", map[string]any{"paths": []string{"maison/DESIGN.md"}}, &read); read.Files[0].Text != "# Maison, revue" {
		t.Errorf("the change is not served: %+v", read.Files)
	}

	// A file past the bound of a file is not read. A request answers its
	// bound and no more: what is left out is to ask again.
	big := strings.Repeat("x", 4<<20)
	large := []string{"gros/trop.txt"}

	writeDefinition(t, filepath.Join(base, "gros", "trop.txt"), big+"x")

	for _, name := range []string{"a", "b", "c", "d", "e"} {
		writeDefinition(t, filepath.Join(base, "gros", name+".txt"), big)
		large = append(large, "gros/"+name+".txt")
	}

	large = append(large, "vide.txt")

	// Decoding into a slice that holds values keeps their other fields.
	read.Files = nil

	if status := a.client.JSON(http.MethodPost, api+"/chartes/read", map[string]any{"paths": large}, &read); status != http.StatusOK {
		t.Fatalf("the large read answered %d", status)
	}

	var outcome []string
	for _, file := range read.Files {
		outcome = append(outcome, file.Error)
	}

	if got := strings.Join(outcome, ","); got != "too_large,,,,,over_budget,over_budget" || len(read.Files[1].Text) != 4<<20 {
		t.Errorf("unexpected outcome of the large read: %s", got)
	}

	// A collection that is wrong is left out. The others are still read.
	writeDefinition(t, filepath.Join(dir, "collections", "autre.yaml"), "nom: Autre\n")
	writeDefinition(t, filepath.Join(dir, "collections", "Mal Nommée", "x.md"), "x")

	if _, out := list(); len(out.Collections) != 1 || out.Collections[0].Key != "chartes" {
		t.Errorf("a wrong collection hides the others: %+v", out)
	}

	if _, page := admin.Raw(http.MethodGet, "/admin/collections", nil); !strings.Contains(string(page), "collections/autre.yaml") || !strings.Contains(string(page), "Activer Chartes") && !strings.Contains(string(page), "Désactiver Chartes") {
		t.Errorf("the administration does not say which collection is wrong")
	}

	if err := os.RemoveAll(filepath.Join(dir, "collections", "Mal Nommée")); err != nil {
		t.Fatalf("%+v", err)
	}

	if err := os.Remove(filepath.Join(dir, "collections", "autre.yaml")); err != nil {
		t.Fatalf("%+v", err)
	}

	// Turned off, or gone from the directory, it is read no more.
	admin.Form("/admin/definitions/collection/disable", map[string][]string{"key": {"chartes"}})

	if _, out := list(); len(out.Collections) != 0 {
		t.Errorf("a collection turned off is listed: %+v", out)
	}

	if status, _ := a.client.Raw(http.MethodPost, api+"/chartes/read", map[string]any{"paths": []string{"vide.txt"}}); status != http.StatusNotFound {
		t.Errorf("a collection turned off answered %d", status)
	}

	// A manifest that is wrong refuses the synchronization.
	writeDefinition(t, filepath.Join(dir, "collections", "chartes.yaml"), "nom: Chartes\n")

	if res := admin.Form("/admin/definitions/sync", nil); res.Request.URL.Query().Get("kind") != "danger" {
		t.Errorf("a wrong manifest of collection was accepted")
	}
}
