package http_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/service"
	httpserver "github.com/bornholm/lightness/internal/http"
	"github.com/bornholm/lightness/internal/testkit"
	"github.com/bornholm/lightness/sdk/plugin/settings"
)

func TestAdmin_PluginObjects(t *testing.T) {
	kind := settings.ObjectType{
		ID: "collection", Label: "Collection", Plural: "Collections de documents", Scopes: []settings.ObjectScope{settings.ScopeInstance},
		Fields: []settings.ObjectField{
			{Name: "description", Label: "Description", Type: settings.FieldString, Required: true},
			{Name: "rules", Label: "Règles", Type: settings.FieldGroup, Required: true, Fields: []settings.ObjectField{
				{Name: "location", Label: "Emplacement", Type: settings.FieldLocation, Required: true},
				{Name: "depth", Label: "Profondeur", Type: settings.FieldInteger, Default: 7},
				{Name: "include", Label: "Inclure", Type: settings.FieldPatterns, Default: []string{"**"}},
			}},
		},
	}
	personal := kind
	personal.ID, personal.Plural, personal.Scopes = "note", "Notes privées", []settings.ObjectScope{settings.ScopePersonal}

	app := testkit.NewApp(t, func(_ *testkit.App, opts *httpserver.Options) {
		opts.PluginObjects.Plugins = func() []service.PluginStatus {
			return []service.PluginStatus{{ID: "library", State: service.PluginReady, Objects: []settings.ObjectType{kind, personal}}}
		}
	})
	app.PublishRules(analystRules()...)
	admin := app.Login(testkit.Verified(testkit.AdminEmail))

	location := &model.ReadLocation{Name: "Partage", Kind: "local-server", Enabled: true, Config: map[string]string{"root": t.TempDir()}}
	if err := app.Store.SaveReadLocation(t.Context(), location); err != nil {
		t.Fatal(err)
	}

	const page = "/admin/objects/library/collection"
	if _, body := admin.Raw(http.MethodGet, "/admin", nil); !strings.Contains(string(body), page) || strings.Contains(string(body), "Notes privées") {
		t.Error("the navigation does not list the types of the instance")
	}
	if _, body := admin.Raw(http.MethodGet, page+"/edit", nil); !strings.Contains(string(body), `name="f_rules.0.location"`) || !strings.Contains(string(body), "Partage") {
		t.Error("the form of a new object does not show its first rule")
	}

	post := func(values url.Values) (int, string) {
		values.Set("_csrf", admin.CSRF)
		res := admin.Do(http.MethodPost, page+"/edit", "application/x-www-form-urlencoded", strings.NewReader(values.Encode()))
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}

		return res.StatusCode, string(body)
	}
	form := url.Values{
		"name": {"Devis"}, "enabled": {"true"}, "f_description": {"Les <devis>"}, "n_rules": {"1"},
		"f_rules.0.location": {location.ID}, "f_rules.0.include": {"Projets/*/devis/**\r\n\r\n  **/*.pdf "},
	}
	with := func(key, value string) url.Values {
		out := url.Values{}
		for k, v := range form {
			out[k] = v
		}
		out.Set(key, value)
		return out
	}

	// Adding a rule saves nothing and keeps what was typed.
	status, body := post(with("action", "add:rules"))
	if status != http.StatusOK || !strings.Contains(body, `name="f_rules.1.location"`) || !strings.Contains(body, "Les &lt;devis&gt;") || !strings.Contains(body, "Projets/*/devis/**") {
		t.Errorf("add: %d", status)
	}
	if _, body = post(with("action", "remove:rules.0")); strings.Contains(body, "Projets/*/devis/**") {
		t.Error("the rule was not removed")
	}

	// A fault names its field, in French.
	if status, body = post(with("f_rules.0.include", "../secrets/**")); status != http.StatusUnprocessableEntity || !strings.Contains(body, `id="f-rules-0-include-fault"`) || !strings.Contains(body, "Un motif est refusé") {
		t.Errorf("bad pattern: %d", status)
	}
	if status, _ = post(with("f_rules.0.depth", "beaucoup")); status != http.StatusUnprocessableEntity {
		t.Errorf("a text for a number: %d", status)
	}
	if status, _ = post(with("f_rules.0.location", "ailleurs")); status != http.StatusUnprocessableEntity {
		t.Errorf("unknown location: %d", status)
	}
	if objects, _ := app.Store.ListPluginObjects(t.Context(), "library"); len(objects) != 0 {
		t.Fatalf("a refused object was saved: %+v", objects)
	}

	if status, _ = post(form); status != http.StatusOK {
		t.Errorf("save: %d", status)
	}
	objects, err := app.Store.ListPluginObjects(t.Context(), "library")
	if err != nil || len(objects) != 1 {
		t.Fatalf("objects = %+v, %v", objects, err)
	}
	var values struct {
		Rules []struct{ Location, Include, Depth any }
	}
	if err := json.Unmarshal([]byte(objects[0].Values), &values); err != nil || len(values.Rules) != 1 || values.Rules[0].Location != location.ID || len(values.Rules[0].Include.([]any)) != 2 || values.Rules[0].Depth != 7.0 {
		t.Errorf("values = %s", objects[0].Values)
	}

	// The location cannot go away under it.
	if res := admin.Form("/admin/read-locations/delete", url.Values{"id": {location.ID}}); res.Request.URL.Query().Get("kind") != "danger" {
		t.Error("a location in use was deleted")
	}

	// A personal type has no page here, nor an unknown one.
	for _, path := range []string{"/admin/objects/library/note", "/admin/objects/library/autre", "/admin/objects/autre/collection"} {
		if status, _ := admin.Raw(http.MethodGet, path, nil); status != http.StatusNotFound {
			t.Errorf("%s: %d", path, status)
		}
	}
	user := app.Login(testkit.Verified("claire@exemple.fr"))
	if status, _ := user.Raw(http.MethodGet, page, nil); status != http.StatusForbidden && status != http.StatusNotFound {
		t.Errorf("a user reads the page: %d", status)
	}

	admin.Form(page+"/delete", url.Values{"id": {objects[0].ID}})
	if objects, _ := app.Store.ListPluginObjects(t.Context(), "library"); len(objects) != 0 {
		t.Errorf("still there: %+v", objects)
	}
}
