package http_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	llmadapter "github.com/bornholm/lightness/internal/adapter/llm"
	"github.com/bornholm/lightness/internal/adapter/oauthflow"
	"github.com/bornholm/lightness/internal/adapter/secret"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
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
	const password, wrong = "mot-de-passe-du-partage-41c7", "un-autre-mot-de-passe-9d3e"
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
				if strings.Contains(flashOf(res), password) || strings.Contains(flashOf(res), wrong) {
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
			save(created.id, wrong, "env:LIGHTNESS_TEST_DAV_PASSWORD")
			if s := get(); len(s.sealed) == 0 || s.config["password_ref"] != "" {
				t.Errorf("typed again: %+v", s)
			}
			diagnose("danger")

			// It is optional: a box removes it.
			admin.Form(path, url.Values{"id": {created.id}, "name": {"Partage"}, "enabled": {"true"}, "config_url": {address}, "clear_secret_password": {"true"}})
			if s := get(); len(s.sealed) != 0 {
				t.Errorf("the password was not removed: %+v", s)
			}
			admin.Form(path, url.Values{
				"id": {created.id}, "name": {"Partage"}, "enabled": {"true"}, "config_url": {address}, "config_username": {"service"}, "secret_password": {password},
			})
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
	if out := logs(); strings.Contains(out, password) || strings.Contains(out, wrong) {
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

// resolved opens a stored reference with every resolver that reads one.
func resolved(t *testing.T, opts *httpserver.Options, ref string) []string {
	t.Helper()

	var values []string
	for _, resolver := range []port.SecretResolver{
		opts.LLM.Secrets, opts.LLM.Tokens.(*llmadapter.UserTokens).Secrets, opts.MCP.Secrets, opts.MCP.OAuth.(*oauthflow.Client).Secrets,
	} {
		value, err := resolver.Resolve(t.Context(), ref)
		if err != nil {
			t.Fatalf("%+v", err)
		}
		values = append(values, value)
	}

	return values
}

// The key of an LLM provider and its OAuth2 client secret are typed, sealed and
// never sent back.
func TestAdmin_TypedLLMSecrets(t *testing.T) {
	const key, client = "sk-instance-77d1", "secret-client-llm-90b2"
	logs := captureLogs(t)
	t.Setenv("LIGHTNESS_TEST_LLM_KEY", "cle-par-reference")
	var opts *httpserver.Options
	app := testkit.NewApp(t, func(_ *testkit.App, o *httpserver.Options) { opts = o })
	admin := app.Login(testkit.Verified(testkit.AdminEmail))
	fake := testkit.NewLLM(t)

	stored := func() model.LLMProvider {
		t.Helper()
		all, err := app.Store.ListProviders(t.Context())
		if err != nil || len(all) != 1 {
			t.Fatalf("providers = %+v, %v", all, err)
		}

		return all[0]
	}
	save := func(id string, extra url.Values) string {
		form := url.Values{"id": {id}, "section": {"connection"}, "name": {"Fake"}, "kind": {"openai"}, "base_url": {fake.BaseURL()}, "auth_mode": {"api_key"}, "enabled": {"true"}}
		for name, value := range extra {
			form[name] = value
		}

		return flashOf(admin.Form("/admin/llm/providers", form))
	}
	sent := func(want string) {
		t.Helper()
		admin.Form("/admin/llm/providers/test", url.Values{"id": {stored().ID}})
		if all := fake.Listings(); len(all) == 0 || all[len(all)-1] != "Bearer "+want {
			t.Errorf("the provider received %v, want %s", all, want)
		}
	}

	for name, form := range map[string]url.Values{
		"nothing":               {},
		"a key as a reference":  {"secret_ref": {key}},
		"a sealed value, typed": {"secret_ref": {"sealed:AAAA"}},
	} {
		message := save("", form)
		if all, _ := app.Store.ListProviders(t.Context()); len(all) != 0 || strings.Contains(message, key) {
			t.Fatalf("%s: %q, %+v", name, message, all)
		}
	}

	save("", url.Values{"secret": {key}})
	created := stored()
	if !strings.HasPrefix(created.SecretRef, port.SealedRefPrefix) || strings.Contains(created.SecretRef, key) {
		t.Fatalf("stored = %q", created.SecretRef)
	}
	sent(key)

	save(created.ID, nil)
	if stored().SecretRef != created.SecretRef {
		t.Error("an empty field changed the key")
	}
	if _, body := page(t, admin, "/admin/llm?provider="+created.ID+"&tab=connection"); strings.Contains(body, key) || strings.Contains(body, port.SealedRefPrefix) || !strings.Contains(body, "Inchangé si vide") {
		t.Error("the page holds the key, or does not say it is kept")
	}

	save(created.ID, url.Values{"secret_ref": {"env:LIGHTNESS_TEST_LLM_KEY"}})
	sent("cle-par-reference")

	// The client secret of the user-token mode is optional: it can be removed.
	oauth := url.Values{"auth_mode": {"user_token"}, "oauth_client_id": {"c"}, "oauth_issuer": {"https://auth.exemple.fr"}}
	oauth.Set("oauth_client_secret", client)
	save(created.ID, oauth)
	if p := stored(); p.SecretRef != "" || strings.Contains(p.OAuth.ClientSecretRef, client) {
		t.Errorf("stored = %+v", p)
	}
	for _, value := range resolved(t, opts, stored().OAuth.ClientSecretRef) {
		if value != client {
			t.Errorf("client secret = %q", value)
		}
	}
	oauth.Del("oauth_client_secret")
	save(created.ID, oauth)
	if stored().OAuth.ClientSecretRef == "" {
		t.Error("an empty field removed the client secret")
	}
	oauth.Set("clear_oauth_client_secret", "true")
	save(created.ID, oauth)
	if ref := stored().OAuth.ClientSecretRef; ref != "" {
		t.Errorf("the client secret is still there: %q", ref)
	}

	if out := logs(); strings.Contains(out, key) || strings.Contains(out, client) {
		t.Error("the logs hold a secret")
	}
}

// The same for the fixed headers and the OAuth client of an MCP server.
func TestAdmin_TypedMCPSecrets(t *testing.T) {
	const key, client = "cle-mcp-5e02", "secret-client-mcp-13fa"
	logs := captureLogs(t)
	var opts *httpserver.Options
	a := newMCPApp(t, func(o *httpserver.Options) { opts = o })

	save := func(existing string, extra url.Values) *http.Response {
		form := url.Values{"id": {"crm"}, "existing": {existing}, "url": {a.fake.Endpoint}, "auth_mode": {"static"}, "enabled": {"true"}}
		for name, value := range extra {
			form[name] = value
		}

		return a.admin.Form("/admin/mcp/servers", form)
	}
	stored := func() *model.MCPServer {
		t.Helper()
		server, err := a.Store.GetMCPServer(t.Context(), "crm")
		if err != nil {
			t.Fatalf("%+v", err)
		}

		return server
	}

	dangerFlash(t, save("", nil), "a server without a secret")
	dangerFlash(t, save("", url.Values{"secret_ref": {"sealed:AAAA"}}), "a sealed value, typed")
	okFlash(t, save("", url.Values{"secret": {key}}), "a typed secret")
	okFlash(t, a.refresh(), "the refresh")
	requests := a.fake.Requests()
	if len(requests) == 0 || requests[len(requests)-1].Get("Authorization") != "Bearer "+key {
		t.Errorf("the server did not receive the secret")
	}

	before := stored().SecretRef
	okFlash(t, save("crm", nil), "an empty field")
	if stored().SecretRef != before || strings.Contains(before, key) {
		t.Error("an empty field changed the secret, or it is in clear")
	}
	if _, body := page(t, a.admin, "/admin/mcp"); strings.Contains(body, key) || strings.Contains(body, port.SealedRefPrefix) || !strings.Contains(body, "Inchangé si vide") {
		t.Error("the page holds the secret, or does not say it is kept")
	}

	// A key that changed: the page says what to do.
	sealer := opts.MCP.Secrets.(*secret.References).Sealer.(*secret.Sealer)
	t.Setenv("LIGHTNESS_TEST_OTHER_KEY", strings.Repeat("cd", 32))
	previous := sealer.KeyRef
	sealer.KeyRef = "env:LIGHTNESS_TEST_OTHER_KEY"
	if res := a.refresh(); !strings.Contains(flashOf(res), "Saisissez-le de nouveau") {
		t.Errorf("message = %q", flashOf(res))
	}
	sealer.KeyRef = previous

	oauth := url.Values{
		"auth_mode": {"oauth_user"}, "oauth_auth_url": {"https://auth.exemple.fr/authorize"}, "oauth_token_url": {"https://auth.exemple.fr/token"},
		"oauth_client_id": {"c"}, "oauth_client_secret": {client},
	}
	okFlash(t, save("crm", oauth), "a typed client secret")
	if server := stored(); server.SecretRef != "" || strings.Contains(server.OAuth.ClientSecretRef, client) {
		t.Errorf("stored = %+v", server)
	}
	for _, value := range resolved(t, opts, stored().OAuth.ClientSecretRef) {
		if value != client {
			t.Errorf("client secret = %q", value)
		}
	}
	oauth.Del("oauth_client_secret")
	oauth.Set("clear_oauth_client_secret", "true")
	okFlash(t, save("crm", oauth), "a public client")
	if ref := stored().OAuth.ClientSecretRef; ref != "" {
		t.Errorf("the client secret is still there: %q", ref)
	}

	if out := logs(); strings.Contains(out, key) || strings.Contains(out, client) {
		t.Error("the logs hold a secret")
	}
}
