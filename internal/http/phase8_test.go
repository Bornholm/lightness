package http_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bornholm/lightness/internal/adapter/netguard"
	"github.com/bornholm/lightness/internal/adapter/secret"
	"github.com/bornholm/lightness/internal/adapter/storage/local"
	"github.com/bornholm/lightness/internal/core/model"
	httpserver "github.com/bornholm/lightness/internal/http"
	"github.com/bornholm/lightness/internal/testkit"
)

const davSecret = "mot-de-passe-du-webdav-8f3a"

type personalApp struct {
	*testkit.App
	dav    *testkit.WebDAV
	shared *model.StorageLocation
}

// newPersonalApp starts an application with an administered location, a
// WebDAV server for the personal locations of alice, and a role that grants
// both. The guard admits the loopback address of the WebDAV server, as
// LIGHTNESS_USER_STORAGE_ALLOWED_HOSTS would.
func newPersonalApp(t *testing.T, extra ...func(opts *httpserver.Options, dav *testkit.WebDAV)) *personalApp {
	t.Helper()

	dav := testkit.NewWebDAV(t, "alice", davSecret)

	app := testkit.NewApp(t, func(_ *testkit.App, opts *httpserver.Options) {
		opts.Storages.Network = testkit.LoopbackGuard(dav.TLS())

		for _, customize := range extra {
			customize(opts, dav)
		}
	})

	shared := &model.StorageLocation{Name: "Stockage partagé", Kind: local.Kind, Config: map[string]string{"root": t.TempDir()}, Enabled: true}
	if err := app.Store.SaveStorage(t.Context(), shared); err != nil {
		t.Fatalf("%+v", err)
	}

	app.PublishRules(analystRules()...)

	a := &personalApp{App: app, dav: dav, shared: shared}
	a.publish(model.ListRule{Allow: []string{shared.ID, model.PersonalStorages}}, model.ListRule{})

	return a
}

// publish sets the storages rule of the analysts and of the instance.
func (a *personalApp) publish(role, instance model.ListRule) {
	a.PublishPolicy("analyst", model.PolicyDocument{
		Storages: role, Templates: model.ListRule{Allow: []string{model.Wildcard}}, Tools: model.ListRule{Allow: []string{model.Wildcard}},
	})
	a.PublishPolicy("", model.PolicyDocument{Storages: instance})
}

// flashOf returns the message a form left on the page it redirected to.
func flashOf(res *http.Response) string {
	return res.Request.URL.Query().Get("flash")
}

func page(t *testing.T, client *testkit.Client, path string) (int, string) {
	t.Helper()

	res := client.Do(http.MethodGet, path, "", nil)
	defer res.Body.Close()

	body, _ := io.ReadAll(res.Body)

	return res.StatusCode, string(body)
}

// davForm is the form of a WebDAV location of alice.
func (a *personalApp) davForm(name, password string) url.Values {
	return url.Values{
		"kind": {"webdav"}, "name": {name}, "enabled": {"true"},
		"config_url": {a.dav.URL}, "config_username": {"alice"}, "secret_password": {password},
	}
}

// personalID finds the identifier of a personal location by its name.
func (a *personalApp) personalID(t *testing.T, owner, name string) string {
	t.Helper()

	user := a.user(t, owner)

	locations, err := a.Store.ListUserStorages(t.Context(), user)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	for _, location := range locations {
		if location.Name == name {
			return location.ID
		}
	}

	t.Fatalf("no location %q for %s", name, owner)

	return ""
}

func (a *personalApp) user(t *testing.T, email string) string {
	t.Helper()

	user, err := a.Store.UpsertUser(t.Context(), model.Identity{Issuer: a.IdP.Issuer(), Subject: "sub-" + email, Email: email, EmailVerified: true, DisplayName: email}, time.Now())
	if err != nil {
		t.Fatalf("%+v", err)
	}

	return user.ID
}

// captureLogs sends what the server logs to a buffer for the time of a test.
func captureLogs(t *testing.T) func() string {
	t.Helper()

	var (
		mu  sync.Mutex
		buf bytes.Buffer
	)

	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()

		return buf.Write(p)
	}), &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	return func() string {
		mu.Lock()
		defer mu.Unlock()

		return buf.String()
	}
}

type writerFunc func(p []byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// P-01: a user creates a location, checks it, and works in a workspace on
// it. The secret goes one way: from the form to the sealed column.
func TestP01_PersonalLocation(t *testing.T) {
	logs := captureLogs(t)
	a := newPersonalApp(t)
	alice := a.Login(testkit.Verified("alice@exemple.fr"))

	if status, body := page(t, alice, "/storages"); status != http.StatusOK || !strings.Contains(body, "Nouvel emplacement WebDAV") || strings.Contains(body, "local-server") {
		t.Fatalf("the page answered %d: %s", status, body)
	}

	// The home page links to the page.
	if _, body := page(t, alice, "/"); !strings.Contains(body, `href="/storages"`) {
		t.Errorf("the home page does not link to the personal locations")
	}

	res := alice.Form("/storages", a.davForm("Mon WebDAV", davSecret))
	if !strings.Contains(flashOf(res), "enregistré") {
		t.Fatalf("save: %q", flashOf(res))
	}

	id := a.personalID(t, "alice@exemple.fr", "Mon WebDAV")

	_, body := page(t, alice, "/storages")
	if strings.Contains(body, davSecret) || !strings.Contains(body, "Inchangé si vide") {
		t.Fatalf("the page shows the secret, or no sign that one is kept")
	}

	if res := alice.Form("/storages/diagnose", url.Values{"id": {id}}); !strings.Contains(flashOf(res), "réussi") {
		t.Fatalf("diagnose: %q", flashOf(res))
	}

	// Saved again without the password: the stored one is kept.
	form := a.davForm("Mon WebDAV renommé", "")
	form.Set("id", id)
	if res := alice.Form("/storages", form); !strings.Contains(flashOf(res), "enregistré") {
		t.Fatalf("update: %q", flashOf(res))
	}
	if res := alice.Form("/storages/diagnose", url.Values{"id": {id}}); !strings.Contains(flashOf(res), "réussi") {
		t.Fatalf("diagnose after an update without the password: %q", flashOf(res))
	}

	// The home page offers both groups.
	_, home := page(t, alice, "/")
	for _, want := range []string{`<optgroup label="Proposés par l'administrateur">`, `<optgroup label="Mes emplacements">`, a.shared.ID, id} {
		if !strings.Contains(home, want) {
			t.Errorf("the creation form lacks %s", want)
		}
	}

	var listed struct {
		Storages []struct {
			ID       string `json:"id"`
			Personal bool   `json:"personal"`
		} `json:"storages"`
	}
	if status := alice.JSON(http.MethodGet, "/api/storages", nil, &listed); status != http.StatusOK || len(listed.Storages) != 2 || listed.Storages[1].ID != id || !listed.Storages[1].Personal {
		t.Fatalf("/api/storages answered %d: %+v", status, listed)
	}

	// A workspace on it: creation, publication, read.
	ws := createWorkspace(t, alice, id, "Sur mon WebDAV")
	publishAs(t, alice, ws, map[string]string{"notes.md": "contenu"})

	res2 := alice.Do(http.MethodGet, "/api/workspaces/"+ws+"/blobs/"+sha("contenu"), "", nil)
	got, _ := io.ReadAll(res2.Body)
	res2.Body.Close()

	if res2.StatusCode != http.StatusOK || string(got) != "contenu" {
		t.Fatalf("blob answered %d: %q", res2.StatusCode, got)
	}

	if status, body := page(t, alice, "/w/"+ws+"/settings"); status != http.StatusOK || !strings.Contains(body, "Mon WebDAV renommé") {
		t.Errorf("the settings page answered %d", status)
	}

	// A wrong password fails the diagnostic without quoting either one.
	form = a.davForm("Mon WebDAV renommé", "mauvais-mot-de-passe")
	form.Set("id", id)
	alice.Form("/storages", form)

	res = alice.Form("/storages/diagnose", url.Values{"id": {id}})
	if message := flashOf(res); !strings.Contains(message, "en échec") || strings.Contains(message, "mauvais-mot-de-passe") || strings.Contains(message, davSecret) {
		t.Fatalf("diagnose with a wrong password: %q", message)
	}

	// Deleting a location that holds a workspace is refused.
	if res := alice.Form("/storages/delete", url.Values{"id": {id}}); !strings.Contains(flashOf(res), "vivent encore") {
		t.Errorf("delete: %q", flashOf(res))
	}

	entries, err := a.Store.ListAudit(t.Context(), 100)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	actions := map[string]int{}
	for _, entry := range entries {
		actions[entry.Action]++

		raw, _ := json.Marshal(entry)
		if strings.Contains(string(raw), davSecret) || strings.Contains(string(raw), "mauvais-mot-de-passe") {
			t.Errorf("an audit entry holds a password: %s", raw)
		}
	}

	if actions["storage.personal.save"] != 3 || actions["storage.personal.diagnose"] != 3 {
		t.Errorf("unexpected audit: %v", actions)
	}

	for _, secret := range []string{davSecret, "mauvais-mot-de-passe"} {
		if strings.Contains(logs(), secret) {
			t.Errorf("the logs hold a password")
		}
	}
}

// P-02: a location belongs to its owner. Another user, and the
// administrator, neither see it nor act on it, and picking it for a
// workspace is answered like a location that does not exist.
func TestP02_Ownership(t *testing.T) {
	a := newPersonalApp(t)
	alice := a.Login(testkit.Verified("alice@exemple.fr"))
	alice.Form("/storages", a.davForm("Le WebDAV d'alice", davSecret))
	id := a.personalID(t, "alice@exemple.fr", "Le WebDAV d'alice")
	requests := a.dav.Requests()

	bob := a.Login(testkit.Verified("bob@exemple.fr"))

	if _, body := page(t, bob, "/storages"); strings.Contains(body, "Le WebDAV d") || strings.Contains(body, id) {
		t.Errorf("bob sees the location of alice")
	}

	if _, body := page(t, bob, "/"); strings.Contains(body, id) {
		t.Errorf("bob is offered the location of alice")
	}

	for _, path := range []string{"/storages/diagnose", "/storages/delete", "/storages/toggle"} {
		if res := bob.Form(path, url.Values{"id": {id}, "enabled": {"false"}}); res.StatusCode != http.StatusNotFound {
			t.Errorf("bob %s answered %d", path, res.StatusCode)
		}
	}

	form := a.davForm("Volé", "autre")
	form.Set("id", id)
	if res := bob.Form("/storages", form); res.StatusCode != http.StatusNotFound {
		t.Errorf("bob changed the location of alice: %d", res.StatusCode)
	}

	theirs, theirsBody := bob.Raw(http.MethodPost, "/api/workspaces", map[string]string{"name": "Intrus", "storage_id": id})
	missing, missingBody := bob.Raw(http.MethodPost, "/api/workspaces", map[string]string{"name": "Intrus", "storage_id": "00000000-0000-4000-8000-000000000000"})

	if theirs != missing || string(theirsBody) != string(missingBody) {
		t.Errorf("their location answered %d %s, a missing one %d %s", theirs, theirsBody, missing, missingBody)
	}

	if res := bob.Form("/workspaces", url.Values{"name": {"Intrus"}, "storage_id": {id}}); res.Request.URL.Path != "/" || res.Request.URL.Query().Get("kind") != "danger" {
		t.Errorf("the creation form accepted the location of alice: %s", res.Request.URL)
	}

	// The administrator.
	root := a.Login(testkit.Verified(testkit.AdminEmail))

	if _, body := page(t, root, "/admin/storages"); strings.Contains(body, "Le WebDAV d") || strings.Contains(body, id) {
		t.Errorf("the administration lists the location of alice")
	}

	for _, path := range []string{"/admin/storages/diagnose", "/admin/storages/delete"} {
		if res := root.Form(path, url.Values{"id": {id}}); res.StatusCode != http.StatusNotFound {
			t.Errorf("admin %s answered %d", path, res.StatusCode)
		}
	}

	if res := root.Form("/admin/storages", url.Values{"id": {id}, "kind": {"webdav"}, "name": {"Repris"}, "config_url": {"https://ailleurs.exemple.fr/"}}); res.StatusCode != http.StatusNotFound {
		t.Errorf("admin changed the location of alice: %d", res.StatusCode)
	}

	if _, body := page(t, root, "/admin/policies/instance"); !strings.Contains(body, `value="@personal"`) {
		t.Errorf("the policy form does not offer the right to personal locations")
	}

	if a.dav.Requests() != requests {
		t.Errorf("the WebDAV server of alice received requests from somebody else")
	}

	if location, err := a.Store.GetStorage(t.Context(), id); err != nil || location.Name != "Le WebDAV d'alice" {
		t.Errorf("the location changed: %+v, %v", location, err)
	}
}

// P-03: without the right, or under an instance interdiction, a user can
// no longer create or check a location, and the workspaces on their
// locations close the way they do on a withdrawn administered location.
func TestP03_Right(t *testing.T) {
	a := newPersonalApp(t)
	alice := a.Login(testkit.Verified("alice@exemple.fr"))
	alice.Form("/storages", a.davForm("Mon WebDAV", davSecret))
	id := a.personalID(t, "alice@exemple.fr", "Mon WebDAV")

	onPersonal := createWorkspace(t, alice, id, "Perso")
	onShared := createWorkspace(t, alice, a.shared.ID, "Partagé")

	for name, rules := range map[string][2]model.ListRule{
		"role":     {{}, {}},
		"instance": {{Allow: []string{a.shared.ID, model.PersonalStorages}}, {Deny: []string{a.shared.ID, model.PersonalStorages}}},
	} {
		t.Run(name, func(t *testing.T) {
			a.publish(rules[0], rules[1])

			personal, personalBody := alice.Raw(http.MethodGet, "/api/workspaces/"+onPersonal, nil)
			shared, sharedBody := alice.Raw(http.MethodGet, "/api/workspaces/"+onShared, nil)

			if personal != http.StatusForbidden || personal != shared || string(personalBody) != string(sharedBody) {
				t.Errorf("personal location: %d %s, administered: %d %s", personal, personalBody, shared, sharedBody)
			}

			if _, body := page(t, alice, "/storages"); !strings.Contains(body, "Emplacements personnels non autorisés") || strings.Contains(body, "Nouvel emplacement") {
				t.Errorf("the page does not say the right is missing")
			}

			if res := alice.Form("/storages", a.davForm("Autre", davSecret)); !strings.Contains(flashOf(res), "non autorisés") {
				t.Errorf("save: %q", flashOf(res))
			}

			if res := alice.Form("/storages/diagnose", url.Values{"id": {id}}); !strings.Contains(flashOf(res), "non autorisés") {
				t.Errorf("diagnose: %q", flashOf(res))
			}

			if _, body := page(t, alice, "/"); strings.Contains(body, "Mes emplacements</option") || strings.Contains(body, `value="`+id+`"`) {
				t.Errorf("the creation form still offers the location")
			}
		})
	}

	// The owner still cleans up.
	if res := alice.Form("/w/"+onPersonal+"/delete", url.Values{"confirm_name": {"Perso"}}); !strings.Contains(flashOf(res), "supprimé") {
		t.Fatalf("delete the workspace: %q", flashOf(res))
	}

	if res := alice.Form("/storages/delete", url.Values{"id": {id}}); !strings.Contains(flashOf(res), "supprimé") {
		t.Fatalf("delete the location: %q", flashOf(res))
	}
}

// P-04: without an encryption key, personal locations are unavailable and
// the page says so.
func TestP04_NoEncryptionKey(t *testing.T) {
	a := newPersonalApp(t, func(opts *httpserver.Options, _ *testkit.WebDAV) {
		sealer := &secret.Sealer{Secrets: secret.Resolver{}}
		opts.Storages.Sealer = sealer
		opts.PersonalStorages.Sealer = sealer
	})
	alice := a.Login(testkit.Verified("alice@exemple.fr"))

	if _, body := page(t, alice, "/storages"); !strings.Contains(body, "aucune clé de chiffrement") || strings.Contains(body, "Nouvel emplacement") {
		t.Errorf("the page does not say the key is missing")
	}

	if res := alice.Form("/storages", a.davForm("Mon WebDAV", davSecret)); !strings.Contains(flashOf(res), "aucune clé de chiffrement") {
		t.Errorf("save: %q", flashOf(res))
	}

	if locations, _ := a.Store.ListUserStorages(t.Context(), a.user(t, "alice@exemple.fr")); len(locations) != 0 {
		t.Errorf("a location was saved: %+v", locations)
	}
}

// P-05: the server does not reach its own network for a user. The guard
// applies when the connection opens, after a save that only checked the
// form.
func TestP05_NetworkGuard(t *testing.T) {
	logs := captureLogs(t)

	// The guard trusts the certificate of the server, but no rule admits
	// its loopback address.
	a := newPersonalApp(t, func(opts *httpserver.Options, dav *testkit.WebDAV) {
		opts.Storages.Network = &netguard.Guard{TLS: dav.TLS()}
	})
	dav := a.dav

	alice := a.Login(testkit.Verified("alice@exemple.fr"))

	if res := alice.Form("/storages", a.davForm("Interne", davSecret)); !strings.Contains(flashOf(res), "enregistré") {
		t.Fatalf("save: %q", flashOf(res))
	}

	id := a.personalID(t, "alice@exemple.fr", "Interne")

	res := alice.Form("/storages/diagnose", url.Values{"id": {id}})
	if message := flashOf(res); !strings.Contains(message, "en échec") || !strings.Contains(message, "not public") || strings.Contains(message, davSecret) {
		t.Fatalf("diagnose: %q", message)
	}

	// Creating an empty workspace writes nothing that must succeed, like
	// on an administered location; publishing to it fails.
	ws := createWorkspace(t, alice, id, "Interne")
	if status := putBlob(t, alice, ws, "contenu"); status < 400 {
		t.Fatalf("a blob was written to an internal address: %d", status)
	}

	if dav.Requests() != 0 {
		t.Fatalf("the internal server received %d requests", dav.Requests())
	}

	// The plain HTTP address is refused at the save.
	form := a.davForm("En clair", davSecret)
	form.Set("config_url", strings.Replace(dav.URL, "https://", "http://", 1))
	if res := alice.Form("/storages", form); !strings.Contains(flashOf(res), "Configuration refusée") {
		t.Errorf("http: %q", flashOf(res))
	}

	// The failed publication was logged, without the password.
	if logged := logs(); !strings.Contains(logged, "not public") || strings.Contains(logged, davSecret) {
		t.Errorf("unexpected logs: %s", logged)
	}
}

// P-06: ten locations at most per user.
func TestP06_Limit(t *testing.T) {
	a := newPersonalApp(t)
	alice := a.Login(testkit.Verified("alice@exemple.fr"))

	for i := range model.MaxPersonalStorages {
		if res := alice.Form("/storages", a.davForm(fmt.Sprintf("WebDAV %d", i), davSecret)); !strings.Contains(flashOf(res), "enregistré") {
			t.Fatalf("location %d: %q", i, flashOf(res))
		}
	}

	if res := alice.Form("/storages", a.davForm("Un de trop", davSecret)); !strings.Contains(flashOf(res), "limite de 10") {
		t.Fatalf("the eleventh: %q", flashOf(res))
	}

	if _, body := page(t, alice, "/storages"); !strings.Contains(body, "Limite de 10 emplacements atteinte") || strings.Contains(body, "Nouvel emplacement") {
		t.Errorf("the page still offers a creation")
	}
}
