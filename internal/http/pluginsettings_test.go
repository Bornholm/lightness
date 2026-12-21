package http_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/testkit"
	"github.com/bornholm/lightness/sdk/plugin/settings"
)

func renderFamily() *settings.Settings {
	floor, ceiling := int64(1<<10), int64(64<<20)

	return &settings.Settings{Label: "Rendu des documents", Description: "Ce que le rendu peut lire.", Fields: []settings.Field{
		{Name: "enabled", Label: "Rendu permis", Type: settings.FieldBoolean, Default: true, Combine: settings.CombineMin},
		{Name: "max_bytes", Label: "Taille d'une page", Type: settings.FieldInteger, Default: 2 << 20, Min: &floor, Max: &ceiling, Unit: settings.UnitBytes, Combine: settings.CombineMin},
		{Name: "level", Label: "Filtrage", Type: settings.FieldChoice, Default: "moderate", Combine: settings.CombineMax, Choices: []settings.Choice{
			{Value: "off", Label: "Aucun"}, {Value: "moderate", Label: "Modéré"}, {Value: "strict", Label: "Strict"},
		}},
		{Name: "title", Label: "Titre", Type: settings.FieldString, Default: "Rapport"},
		{Name: "words", Label: "Mots interdits", Type: settings.FieldStrings, Default: []string{}, Combine: settings.CombineUnion},
		{Name: "domains", Label: "Domaines", Type: settings.FieldListRule, Default: settings.ListRule{}},
	}}
}

// The administrator edits the family of a plugin in the form of a policy,
// and the values go in the draft.
func TestAdmin_PluginSettings(t *testing.T) {
	a, plugins := newRemoteApp(t)
	plugins.settings = renderFamily()

	// A plugin that is gone keeps its values through a save. A value the
	// family no longer accepts is said, then dropped.
	a.PublishPolicy("", model.PolicyDocument{Plugins: map[string]model.PluginValues{
		"gone":       {"limit": json.RawMessage(`3`)},
		"render-pdf": {"title": json.RawMessage(`42`), "renamed": json.RawMessage(`4096`)},
	}})

	admin := a.Login(testkit.Verified(testkit.AdminEmail))
	const path = "/admin/policies/instance"

	body := adminPage(t, admin, path)
	for _, want := range []string{
		"Rendu des documents", "Ce que le rendu peut lire.", "Plugin render-pdf",
		`name="plugin.render-pdf" value="1"`, `name="plugin.render-pdf.max_bytes"`, `placeholder="2"`, `>Mio<`, `max="64"`,
		"Défaut : oui", "Défaut : Modéré", `name="plugin.render-pdf.domains.allow"`,
		"Plafond de tous les rôles.", "Non ici l&#39;interdit à tous les rôles.",
		"La valeur enregistrée, <code>42</code>, ne convient plus à cette version du plugin.",
		"ses appels sont refusés tant qu'elle reste", "Valeurs de champs que le plugin ne déclare plus :", "<code>renamed</code>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}

	form := url.Values{
		"action":                          {"save"},
		"plugin.render-pdf":               {"1"},
		"plugin.render-pdf.enabled":       {"false"},
		"plugin.render-pdf.max_bytes":     {"0,5"},
		"plugin.render-pdf.level":         {"strict"},
		"plugin.render-pdf.title":         {""},
		"plugin.render-pdf.words":         {"secret\n\nsecret\nconfidentiel"},
		"plugin.render-pdf.domains.allow": {"*.gouv.fr\n*.fr"},
		"plugin.render-pdf.domains.deny":  {"x.gouv.fr"},
		"plugin.other.max_bytes":          {"9"},
	}
	if res := admin.Form(path, form); res.StatusCode != http.StatusOK {
		t.Fatalf("save: %d", res.StatusCode)
	}

	draft, err := a.Store.DraftPolicy(t.Context(), model.ScopeInstance, "")
	if err != nil {
		t.Fatalf("%+v", err)
	}

	got, _ := json.Marshal(draft.Document.Plugins)
	want := `{"gone":{"limit":3},"render-pdf":{"domains":{"allow":["*.gouv.fr","*.fr"],"deny":["x.gouv.fr"]},"enabled":false,"level":"strict","max_bytes":524288,"words":["secret","confidentiel"]}}`
	if string(got) != want {
		t.Errorf("plugins = %s\nwant      %s", got, want)
	}

	// The page shows the draft, and what changed since the published version.
	body = adminPage(t, admin, path)
	if strings.Contains(body, "ne déclare plus") || strings.Contains(body, "refusés tant") {
		t.Error("the page still flags the values the save dropped")
	}
	for _, want := range []string{`value="0.5"`, `<option value="strict" selected>`, "confidentiel", "Taille d&#39;une page : défaut → 0.5 Mio"} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}

	// A value out of the bounds is refused, and nothing is saved.
	form.Set("plugin.render-pdf.max_bytes", "128")
	form.Set("plugin.render-pdf.level", "")
	res := admin.Form(path, form)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("save: %d", res.StatusCode)
	}

	if flash := flashOf(res); !strings.Contains(flash, "Rien n'est enregistré. Rendu des documents, Taille d'une page : au plus 64 Mio") {
		t.Errorf("the refusal is not said: %q", flash)
	}

	draft, _ = a.Store.DraftPolicy(t.Context(), model.ScopeInstance, "")
	if string(draft.Document.Plugins["render-pdf"]["level"]) != `"strict"` {
		t.Errorf("a refused form changed the draft: %s", draft.Document.Plugins["render-pdf"])
	}

	// A form drawn before the family was known does not show it: saving it
	// keeps the stored values of the family.
	form.Del("plugin.render-pdf")
	form.Set("plugin.render-pdf.max_bytes", "")
	if res := admin.Form(path, form); res.StatusCode != http.StatusOK {
		t.Fatalf("save: %d", res.StatusCode)
	}

	draft, _ = a.Store.DraftPolicy(t.Context(), model.ScopeInstance, "")
	if string(draft.Document.Plugins["render-pdf"]["max_bytes"]) != `524288` {
		t.Errorf("a form without the family lost its values: %s", draft.Document.Plugins["render-pdf"])
	}
}
