package http_test

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/testkit"
)

func TestAdmin_ReadLocations(t *testing.T) {
	app := testkit.NewApp(t)
	app.PublishRules(analystRules()...)
	admin := app.Login(testkit.Verified(testkit.AdminEmail))

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "note.md"), []byte("bonjour"), 0o600); err != nil {
		t.Fatal(err)
	}

	const page = "/admin/read-locations"
	flashOf := func(res *http.Response) (string, string) {
		q := res.Request.URL.Query()
		return q.Get("kind"), q.Get("flash")
	}
	form := url.Values{"kind": {"local-server"}, "name": {"Partage"}, "config_root": {root}, "enabled": {"true"}}

	admin.Form(page, form)
	locations, err := app.Store.ListReadLocations(t.Context(), "")
	if err != nil || len(locations) != 1 || locations[0].Config["root"] != root || !locations[0].Enabled {
		t.Fatalf("locations = %+v, %v", locations, err)
	}
	id := locations[0].ID

	// It is not a place for workspaces.
	if storages, _ := app.Store.ListStorages(t.Context()); len(storages) != 0 {
		t.Errorf("it is also a storage location: %+v", storages)
	}

	if kind, flash := flashOf(admin.Form(page+"/diagnose", url.Values{"id": {id}})); kind != "ok" || !strings.Contains(flash, "1 fichier, 7") {
		t.Errorf("diagnostic: %s %s", kind, flash)
	}
	if entries, _ := os.ReadDir(root); len(entries) != 1 {
		t.Errorf("the diagnostic wrote to the location: %v", entries)
	}

	// A change keeps the kind, whatever the form says.
	missing := filepath.Join(root, "absent")
	admin.Form(page, url.Values{"id": {id}, "kind": {"s3"}, "name": {"Partage"}, "config_root": {missing}})
	if location, err := app.Store.GetReadLocation(t.Context(), id); err != nil || location.Kind != "local-server" || location.Enabled || location.Config["root"] != missing {
		t.Errorf("location = %+v, %v", location, err)
	}
	if kind, _ := flashOf(admin.Form(page+"/diagnose", url.Values{"id": {id}})); kind != "danger" {
		t.Error("a missing directory passed the diagnostic")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Errorf("the diagnostic created the directory: %v", err)
	}

	if kind, _ := flashOf(admin.Form(page, url.Values{
		"kind": {"s3"}, "name": {"Objets"}, "config_endpoint": {"s3.exemple.fr"}, "config_bucket": {"b"},
		"config_access_key_ref": {"AKIAEXAMPLE"}, "config_secret_key_ref": {"env:X"},
	})); kind != "danger" {
		t.Error("a raw secret was accepted")
	}

	// The connection of a storage location fills the form.
	source := &model.StorageLocation{Name: "Nuage", Kind: "webdav", Enabled: true, Config: map[string]string{"url": "https://nuage.exemple.fr/lightness/", "password_ref": "env:NUAGE"}}
	if err := app.Store.SaveStorage(t.Context(), source); err != nil {
		t.Fatal(err)
	}
	if _, body := admin.Raw(http.MethodGet, page+"?from="+source.ID, nil); !strings.Contains(string(body), "https://nuage.exemple.fr/lightness/") || !strings.Contains(string(body), "env:NUAGE") || !strings.Contains(string(body), "URL du dossier à lire") {
		t.Error("the connection was not reused")
	}
	personal := &model.StorageLocation{Name: "À Alice", OwnerID: "alice", Kind: "webdav", Config: map[string]string{"url": "https://alice.exemple.fr/"}}
	if err := app.Store.SaveStorage(t.Context(), personal); err != nil {
		t.Fatal(err)
	}
	if status, body := admin.Raw(http.MethodGet, page+"?from="+personal.ID, nil); status != http.StatusNotFound || strings.Contains(string(body), "alice.exemple.fr") {
		t.Errorf("the personal location of a user was reused: %d", status)
	}

	admin.Form(page+"/delete", url.Values{"id": {id}})
	if locations, _ := app.Store.ListReadLocations(t.Context(), ""); len(locations) != 0 {
		t.Errorf("still there: %+v", locations)
	}

	user := app.Login(testkit.Verified("claire@exemple.fr"))
	if status, _ := user.Raw(http.MethodGet, page, nil); status != http.StatusForbidden && status != http.StatusNotFound {
		t.Errorf("a user reads the page: %d", status)
	}
}
