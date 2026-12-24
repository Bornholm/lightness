package http_test

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
	httpserver "github.com/bornholm/lightness/internal/http"
	"github.com/bornholm/lightness/internal/setup"
	"github.com/bornholm/lightness/internal/testkit"
	"github.com/bornholm/lightness/sdk/plugin/settings"
)

// listingRunner keeps the runs it gets, with the files of their locations.
type listingRunner struct {
	readers port.ReaderFactory

	mu   sync.Mutex
	last service.PluginRun
	runs int
}

func (r *listingRunner) RunJob(_ context.Context, run service.PluginRun) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.last, r.runs = run, r.runs+1

	return nil
}

func (r *listingRunner) PreviewJob(ctx context.Context, run service.PluginRun) (*service.PluginTable, error) {
	table := &service.PluginTable{Columns: []string{"Fichier"}, Message: "réglages " + string(run.Objects[0].Settings)}
	for i := range run.Locations {
		reader, err := r.readers.OpenReader(ctx, &run.Locations[i])
		if err != nil {
			return nil, err
		}
		files, err := reader.Scan(ctx, "")
		if err != nil {
			return nil, err
		}
		for _, file := range files {
			table.Rows = append(table.Rows, []string{file.Key})
		}
	}

	return table, nil
}

// wait returns the first run after n that satisfies want.
func (r *listingRunner) wait(t *testing.T, want func(service.PluginRun) bool) service.PluginRun {
	t.Helper()

	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		r.mu.Lock()
		last := r.last
		r.mu.Unlock()
		if want(last) {
			return last
		}
	}
	t.Fatalf("no such run: %+v", r.last)

	return service.PluginRun{}
}

// L-05: a user makes objects of their own from locations of their own. Another
// user and an administrator get 404, and a wildcard does not give the right.
func TestPersonalObjects(t *testing.T) {
	kind := settings.ObjectType{
		ID: "collection", Label: "Collection", Plural: "Collections de documents",
		Scopes: []settings.ObjectScope{settings.ScopeInstance, settings.ScopePersonal},
		Fields: []settings.ObjectField{{Name: "location", Label: "Emplacement", Type: settings.FieldLocation, Required: true}},
	}
	runner := &listingRunner{}
	var jobs *service.PluginJobs

	logs := captureLogs(t)
	a := newPersonalApp(t, func(opts *httpserver.Options, _ *testkit.WebDAV) {
		runner.readers, jobs = opts.Storages, opts.PluginJobs
		opts.PluginJobs.Runner = runner
		opts.PluginObjects.Plugins = func() []service.PluginStatus {
			return []service.PluginStatus{{
				ID: "library", State: service.PluginReady, Objects: []settings.ObjectType{kind},
				Job: &service.PluginJobInfo{Label: "Indexer", Interval: time.Hour, Preview: true},
				Settings: &settings.Settings{Label: "Limites", Fields: []settings.Field{
					{Name: "files", Label: "Fichiers", Type: settings.FieldInteger, Default: 7},
				}},
			}}
		}
	})
	t.Cleanup(setup.StartJobs(jobs))

	grant := func(entries ...string) {
		a.PublishPolicy("analyst", model.PolicyDocument{
			Storages: model.ListRule{Allow: []string{model.PersonalStorages}},
			Objects:  map[string]*model.ListRule{"library/collection": {Allow: entries}},
		})
	}

	const objects, reads = "/objects/library/collection", "/read-locations"
	alice, bob := a.Login(testkit.Verified("alice@exemple.fr")), a.Login(testkit.Verified("bob@exemple.fr"))
	admin := a.Login(testkit.Verified(testkit.AdminEmail))
	aliceID := a.user(t, "alice@exemple.fr")

	// A wildcard is not enough.
	grant(model.Wildcard)
	if _, body := page(t, alice, "/"); strings.Contains(body, objects) {
		t.Error("the page is offered without the right")
	}
	if status, body := page(t, alice, objects); status != http.StatusOK || strings.Contains(body, objects+"/edit") || !strings.Contains(body, "ne permet pas") {
		t.Errorf("without the right: %d", status)
	}
	if res := alice.Form(reads, a.davForm("Mes notes", davSecret)); !strings.Contains(flashOf(res), "ne permet pas") {
		t.Errorf("a location without the right: %q", flashOf(res))
	}

	grant(model.PersonalObjects)
	if _, body := page(t, alice, "/"); !strings.Contains(body, `href="`+objects+`"`) {
		t.Error("the page is not in the navigation")
	}

	// The connection of a storage location is taken over, password included.
	if err := os.MkdirAll(filepath.Join(a.dav.Dir, "lightness"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a.dav.Dir, "lightness", "note.md"), []byte("bonjour"), 0o600); err != nil {
		t.Fatal(err)
	}
	alice.Form("/storages", a.davForm("Mon WebDAV", davSecret))
	storage := a.personalID(t, "alice@exemple.fr", "Mon WebDAV")
	if _, body := page(t, alice, reads+"?from="+storage); !strings.Contains(body, `name="from" value="`+storage+`"`) || strings.Contains(body, davSecret) {
		t.Error("the form does not take the connection over")
	}
	if status, body := page(t, bob, reads+"?from="+storage); status != http.StatusOK || strings.Contains(body, "Mon WebDAV") || strings.Contains(body, `name="from"`) {
		t.Errorf("the connection of somebody else: %d", status)
	}
	form := a.davForm("Mes notes", "")
	form.Set("from", storage)
	if res := bob.Form(reads, form); res.StatusCode != http.StatusNotFound {
		t.Errorf("bob takes the password of alice: %d", res.StatusCode)
	}
	if res := alice.Form(reads, form); !strings.Contains(flashOf(res), "enregistré") {
		t.Fatalf("save: %q", flashOf(res))
	}
	locations, err := a.Store.ListReadLocations(t.Context(), aliceID)
	if err != nil || len(locations) != 1 {
		t.Fatalf("locations = %+v, %v", locations, err)
	}
	location := locations[0].ID
	if res := alice.Form(reads+"/diagnose", url.Values{"id": {location}}); !strings.Contains(flashOf(res), "réussi : 1 fichier") {
		t.Errorf("diagnose: %q", flashOf(res))
	}

	// Nobody else sees the location, not even to name it in an object.
	if _, body := page(t, admin, "/admin/read-locations"); strings.Contains(body, "Mes notes") {
		t.Error("the administrator sees the location of a user")
	}
	for name, res := range map[string]*http.Response{
		"bob deletes":        bob.Form(reads+"/delete", url.Values{"id": {location}}),
		"bob diagnoses":      bob.Form(reads+"/diagnose", url.Values{"id": {location}}),
		"the admin deletes":  admin.Form("/admin/read-locations/delete", url.Values{"id": {location}}),
		"the admin checks":   admin.Form("/admin/read-locations/diagnose", url.Values{"id": {location}}),
		"the admin takes it": admin.Form("/admin/read-locations", url.Values{"id": {location}, "name": {"Pris"}}),
	} {
		if res.StatusCode != http.StatusNotFound {
			t.Errorf("%s: %d", name, res.StatusCode)
		}
	}
	object := func(name string) url.Values {
		return url.Values{"action": {"save"}, "name": {name}, "enabled": {"true"}, "f_location": {location}}
	}
	if res := bob.Form(objects+"/edit", object("Volée")); res.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("bob names the location of alice: %d", res.StatusCode)
	}
	if res := admin.Form("/admin"+objects+"/edit", object("Volée")); res.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("the admin names the location of alice: %d", res.StatusCode)
	}

	// The preview reads the location of the owner, with their settings.
	form = object("Mes notes")
	form.Set("action", "preview")
	form.Set("_csrf", alice.CSRF)
	res := alice.Do(http.MethodPost, objects+"/edit", "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
	body := make([]byte, 1<<20)
	n := 0
	for {
		read, err := res.Body.Read(body[n:])
		if n += read; err != nil {
			break
		}
	}
	res.Body.Close()
	if text := string(body[:n]); !strings.Contains(text, "note.md") || !strings.Contains(text, "{&#34;files&#34;:7}") {
		t.Error("the preview does not show the files and the settings of the owner")
	}

	alice.Form(objects+"/edit", object("Mes notes"))
	run := runner.wait(t, func(run service.PluginRun) bool { return len(run.Objects) == 1 })
	if got := run.Objects[0]; got.Group == "" || strings.Contains(got.Group, aliceID) || string(got.Settings) != `{"files":7}` || len(run.Locations) != 1 {
		t.Errorf("run = %+v", run)
	}
	id := run.Objects[0].ID

	if res := alice.Form(reads+"/delete", url.Values{"id": {location}}); !strings.Contains(flashOf(res), "sert encore") {
		t.Errorf("a location in use was deleted: %q", flashOf(res))
	}

	// The object is there for alice alone.
	if _, body := page(t, admin, "/admin"+objects); strings.Contains(body, "Mes notes") {
		t.Error("the administrator sees the object of a user")
	}
	for name, client := range map[string]*testkit.Client{"bob": bob, "the admin": admin} {
		// The role of the administrator does not even give the page.
		status, body := page(t, client, objects+"/edit?id="+id)
		if strings.Contains(body, "Mes notes") || name == "bob" && status != http.StatusNotFound {
			t.Errorf("%s opens the object: %d", name, status)
		}
		if res := client.Form(objects+"/delete", url.Values{"id": {id}}); res.StatusCode != http.StatusNotFound {
			t.Errorf("%s deletes the object: %d", name, res.StatusCode)
		}
	}
	for _, action := range []string{"/delete", "/confirm"} {
		if res := admin.Form("/admin"+objects+action, url.Values{"id": {id}, "key": {"k"}}); res.StatusCode != http.StatusNotFound {
			t.Errorf("the admin, %s: %d", action, res.StatusCode)
		}
	}

	// The right goes away: the plugin forgets the object, its owner keeps it.
	grant(model.Wildcard)
	jobs.Ask("library")
	runner.wait(t, func(run service.PluginRun) bool { return len(run.Objects) == 0 })
	if status, body := page(t, alice, objects); status != http.StatusOK || !strings.Contains(body, "Mes notes") || strings.Contains(body, objects+"/edit") {
		t.Errorf("after the loss of the right: %d", status)
	}
	if res := alice.Form(objects+"/edit", object("Encore")); res.StatusCode != http.StatusOK || !strings.Contains(flashOf(res), "ne permet pas") {
		t.Errorf("an object without the right: %d %q", res.StatusCode, flashOf(res))
	}
	alice.Form(objects+"/delete", url.Values{"id": {id}})
	if left, _ := a.Store.ListAllPluginObjects(t.Context()); len(left) != 0 {
		t.Errorf("still there: %+v", left)
	}

	if strings.Contains(logs(), davSecret) {
		t.Error("the logs hold the password")
	}
}
