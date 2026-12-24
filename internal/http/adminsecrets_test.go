package http_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bornholm/lightness/internal/adapter/secret"
	"github.com/bornholm/lightness/internal/core/model"
	httpserver "github.com/bornholm/lightness/internal/http"
	"github.com/bornholm/lightness/internal/testkit"
	xwebdav "golang.org/x/net/webdav"
)

// plainDAV is a WebDAV server without TLS, as an administered location may use.
func plainDAV(t *testing.T, password string) string {
	t.Helper()

	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "partage"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "partage", "note.md"), []byte("bonjour"), 0o600); err != nil {
		t.Fatal(err)
	}

	handler := &xwebdav.Handler{FileSystem: xwebdav.Dir(dir), LockSystem: xwebdav.NewMemLS()}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, _ := r.BasicAuth(); u != "service" || p != password {
			http.Error(w, "unauthorized", http.StatusUnauthorized)

			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)

	return server.URL + "/partage/"
}

// An administrator types the password of a location: it is sealed, never sent
// back, and a reference still works in its place.
func TestAdmin_TypedLocationSecret(t *testing.T) {
	const password = "mot-de-passe-du-partage-41c7"
	logs := captureLogs(t)
	t.Setenv("LIGHTNESS_TEST_DAV_PASSWORD", password)
	address := plainDAV(t, password)
	app := testkit.NewApp(t)
	app.PublishRules(analystRules()...)
	admin := app.Login(testkit.Verified(testkit.AdminEmail))

	type stored struct {
		id     string
		config map[string]string
		sealed []byte
	}

	storage := func() stored {
		all, err := app.Store.ListStorages(t.Context())
		if err != nil || len(all) != 1 {
			t.Fatalf("storages = %+v, %v", all, err)
		}

		return stored{all[0].ID, all[0].Config, all[0].SealedSecrets["password"]}
	}
	read := func() stored {
		all, err := app.Store.ListReadLocations(t.Context(), "")
		if err != nil || len(all) != 1 {
			t.Fatalf("read locations = %+v, %v", all, err)
		}

		return stored{all[0].ID, all[0].Config, all[0].SealedSecrets["password"]}
	}

	for path, get := range map[string]func() stored{"/admin/storages": storage, "/admin/read-locations": read} {
		t.Run(path, func(t *testing.T) {
			save := func(id, typed, ref string) *http.Response {
				return admin.Form(path, url.Values{
					"id": {id}, "kind": {"webdav"}, "name": {"Partage"}, "enabled": {"true"}, "config_url": {address},
					"config_username": {"service"}, "secret_password": {typed}, "config_password_ref": {ref},
				})
			}
			diagnose := func(want string) {
				t.Helper()

				res := admin.Form(path+"/diagnose", url.Values{"id": {get().id}})
				if got := res.Request.URL.Query().Get("kind"); got != want {
					t.Errorf("diagnostic = %s, want %s: %s", got, want, flashOf(res))
				}
				if strings.Contains(flashOf(res), password) {
					t.Error("the message holds the password")
				}
			}

			save("", password, "")
			created := get()
			if len(created.sealed) == 0 || strings.Contains(string(created.sealed), password) || created.config["password"] != "" || created.config["password_ref"] != "" {
				t.Fatalf("stored = %+v", created)
			}
			diagnose("ok")
			if _, body := page(t, admin, path); strings.Contains(body, password) || !strings.Contains(body, "Inchangé si vide") {
				t.Error("the page holds the password, or does not say it is kept")
			}

			// Empty, the field keeps the password.
			save(created.id, "", "")
			if string(get().sealed) != string(created.sealed) {
				t.Error("an empty field changed the password")
			}

			// A reference replaces it, and a typed password the reference.
			save(created.id, "", "env:LIGHTNESS_TEST_DAV_PASSWORD")
			if s := get(); len(s.sealed) != 0 || s.config["password_ref"] == "" {
				t.Errorf("with a reference: %+v", s)
			}
			diagnose("ok")
			save(created.id, "un-autre", "env:LIGHTNESS_TEST_DAV_PASSWORD")
			if s := get(); len(s.sealed) == 0 || s.config["password_ref"] != "" {
				t.Errorf("typed again: %+v", s)
			}
			diagnose("danger")
			save(created.id, password, "")
		})
	}

	// A read-only location starts from the connection of a storage location,
	// password included, whatever kind the form gives.
	source := storage()
	if err := app.Store.DeleteReadLocation(t.Context(), read().id); err != nil {
		t.Fatal(err)
	}
	if _, body := page(t, admin, "/admin/read-locations?from="+source.id); strings.Contains(body, password) || !strings.Contains(body, `name="from" value="`+source.id+`"`) {
		t.Error("the form does not name the connection, or holds the password")
	}
	admin.Form("/admin/read-locations", url.Values{
		"from": {source.id}, "kind": {"s3"}, "name": {"Repris"}, "enabled": {"true"}, "config_url": {address}, "config_username": {"service"},
	})
	if res := admin.Form("/admin/read-locations/diagnose", url.Values{"id": {read().id}}); res.Request.URL.Query().Get("kind") != "ok" {
		t.Errorf("the password was not reused: %s", flashOf(res))
	}

	// The personal location of a user gives nothing.
	personal := &model.StorageLocation{Name: "À Alice", OwnerID: "alice", Kind: "webdav", SealedSecrets: map[string][]byte{"password": source.sealed}}
	if err := app.Store.SaveStorage(t.Context(), personal); err != nil {
		t.Fatal(err)
	}
	if res := admin.Form("/admin/read-locations", url.Values{"from": {personal.ID}, "name": {"Pris"}, "config_url": {address}}); res.StatusCode != http.StatusNotFound {
		t.Errorf("the password of a user was reused: %d", res.StatusCode)
	}

	// S3 needs its keys, typed or referred to.
	s3 := url.Values{"kind": {"s3"}, "name": {"Objets"}, "config_endpoint": {"s3.exemple.fr"}, "config_bucket": {"b"}, "secret_access_key": {"AKIA"}}
	if res := admin.Form("/admin/storages", s3); !strings.Contains(flashOf(res), "Champ obligatoire manquant : Clé secrète") {
		t.Errorf("a missing key was accepted: %s", flashOf(res))
	}

	entries, err := app.Store.ListAudit(t.Context(), 100)
	if err != nil || len(entries) == 0 {
		t.Fatalf("audit: %d entries, %v", len(entries), err)
	}
	for _, entry := range entries {
		if strings.Contains(entry.Target+entry.Decision+entry.Status, password) {
			t.Errorf("the audit log holds the password: %+v", entry)
		}
	}
	if strings.Contains(logs(), password) {
		t.Error("the logs hold the password")
	}
}

// Without a key nothing can be sealed: the page says so, and references work.
func TestAdmin_TypedLocationSecretWithoutKey(t *testing.T) {
	app := testkit.NewApp(t, func(_ *testkit.App, opts *httpserver.Options) {
		opts.Storages.Sealer = &secret.Sealer{Secrets: secret.Resolver{}}
	})
	app.PublishRules(analystRules()...)
	admin := app.Login(testkit.Verified(testkit.AdminEmail))

	form := url.Values{"kind": {"webdav"}, "name": {"Partage"}, "config_url": {"https://dav.exemple.fr/"}, "secret_password": {"secret-tapé"}}
	res := admin.Form("/admin/storages", form)
	if message := flashOf(res); !strings.Contains(message, "aucune clé de chiffrement") || strings.Contains(message, "secret-tapé") {
		t.Errorf("message = %q", message)
	}
	if all, _ := app.Store.ListStorages(t.Context()); len(all) != 0 {
		t.Errorf("a location was saved: %+v", all)
	}
	if _, body := page(t, admin, "/admin/storages"); !strings.Contains(body, "Saisie indisponible") {
		t.Error("the page does not say why the field is off")
	}

	form.Del("secret_password")
	form.Set("config_password_ref", "env:PARTAGE")
	if res := admin.Form("/admin/storages", form); res.Request.URL.Query().Get("kind") != "ok" {
		t.Errorf("a reference was refused: %s", flashOf(res))
	}
}
