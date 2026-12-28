package http_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/testkit"
)

func catalogOf(client *testkit.Client) []model.CatalogEntry {
	var listed struct {
		Models []model.CatalogEntry `json:"models"`
	}
	client.JSON(http.MethodGet, "/api/models", nil, &listed)

	return listed.Models
}

func ids(entries []model.CatalogEntry) []string {
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		out = append(out, entry.ModelID)
	}

	slices.Sort(out)

	return out
}

// A provider in user-token mode that discovers its models gives each user
// the list the provider grants them, read with their own token.
func TestLLM_DiscoveredModelsPerUser(t *testing.T) {
	app := testkit.NewApp(t)
	app.PublishRules(analystRules()...)

	fake := testkit.NewLLM(t)
	ctx := context.Background()

	// The first token that lists is the one of the first user to link.
	var (
		mu    sync.Mutex
		first string
	)

	fake.Models = func(authorization string) (int, []map[string]any) {
		mu.Lock()
		defer mu.Unlock()

		if !strings.HasPrefix(authorization, "Bearer access-") {
			return http.StatusUnauthorized, nil
		}

		if first == "" {
			first = authorization
		}

		if authorization != first {
			return http.StatusOK, []map[string]any{{"id": "petit"}}
		}

		return http.StatusOK, []map[string]any{
			{"id": "cadoles/auto", "name": "Cadoles auto", "context_length": 200000, "top_provider": map[string]any{"max_completion_tokens": 8000}},
			{"id": "nu"},
			{"id": "interdit"},
			{"id": "routeur", "xolo": map[string]any{"kind": "decision"}},
			{"id": "images", "architecture": map[string]any{"output_modalities": []string{"image"}}},
			{"id": "@link"},
		}
	}

	provider := &model.LLMProvider{
		Name: "Passerelle", Kind: "openai", BaseURL: fake.BaseURL(), AuthMode: model.AuthUserToken, Enabled: true,
		OAuth:          model.OAuthClient{Issuer: app.IdP.Issuer(), ClientID: "llm-client", Scopes: []string{"openid"}},
		DiscoverModels: true, DefaultContextWindow: 32000, DefaultMaxOutputTokens: 4000,
	}
	if err := app.Store.SaveProvider(ctx, provider); err != nil {
		t.Fatalf("%+v", err)
	}

	id := func(name string) string { return model.DiscoveredID(provider.ID, name) }

	app.PublishPolicy("analyst", model.PolicyDocument{Models: model.ListRule{
		Allow: []string{id("*")}, Deny: []string{id("interdit")},
	}})

	alice := app.Login(testkit.Verified("a.martin@exemple.fr"))

	// Not linked: the only entry is the one that leads to the linking, and
	// the provider was not asked anything.
	entries := catalogOf(alice)
	if len(entries) != 1 || entries[0].ModelID != id("@link") || entries[0].Linked {
		t.Fatalf("expected the link entry alone, got %+v", entries)
	}

	status, raw := complete(alice, id("@link"))

	var body testkit.APIError
	_ = json.Unmarshal(raw, &body)

	if status != http.StatusConflict || body.Error.Code != "reauth_required" || body.Error.ProviderID != provider.ID {
		t.Fatalf("expected reauth_required, got %d %s", status, raw)
	}

	if n := len(fake.Listings()); n != 0 {
		t.Fatalf("the provider was asked for its models without a token: %d", n)
	}

	link := func(client *testkit.Client) {
		t.Helper()

		res := client.Do(http.MethodGet, "/llm/"+url.PathEscape(provider.ID)+"/link", "", nil)
		res.Body.Close()

		if res.StatusCode != http.StatusOK {
			t.Fatalf("the link flow failed: %d on %s", res.StatusCode, res.Request.URL)
		}
	}

	link(alice)

	entries = catalogOf(alice)
	if got, want := ids(entries), []string{id("cadoles/auto"), id("nu")}; !slices.Equal(got, want) {
		t.Fatalf("catalog of the first user: got %v, want %v", got, want)
	}

	for _, entry := range entries {
		switch {
		case !entry.Discovered || !entry.Linked:
			t.Errorf("entry not marked discovered and linked: %+v", entry)
		case entry.ModelID == id("cadoles/auto") && (entry.ContextWindow != 200000 || entry.Label != "Cadoles auto"):
			t.Errorf("the card of the provider was not used: %+v", entry)
		case entry.ModelID == id("nu") && entry.ContextWindow != 32000:
			t.Errorf("the default window was not used: %+v", entry)
		}
	}

	// The catalog was read several times: the provider listed once.
	catalogOf(alice)

	if listings := fake.Listings(); len(listings) != 1 || listings[0] != first {
		t.Fatalf("expected one listing with the token of the user, got %v", listings)
	}

	if status, raw := complete(alice, id("cadoles/auto")); status != http.StatusOK {
		t.Fatalf("expected a stream, got %d %s", status, raw)
	}

	calls := fake.Calls()
	if len(calls) != 1 || calls[0].Model != "cadoles/auto" || calls[0].Authorization != first {
		t.Fatalf("the provider did not get the model and the token of the user: %+v", calls)
	}

	// Denied by the policy, or left out of the listing: refused before
	// any call.
	for name, reason := range map[string]string{"interdit": "role_deny", "routeur": "unavailable", "inconnu": "unavailable"} {
		status, raw := complete(alice, id(name))
		_ = json.Unmarshal(raw, &body)

		if status != http.StatusForbidden || body.Error.Code != "model_not_allowed" || body.Error.Reason != reason {
			t.Errorf("%s: expected model_not_allowed (%s), got %d %s", name, reason, status, raw)
		}
	}

	// Another user gets their own list, and none of the models of the
	// first.
	bob := app.Login(testkit.Verified("b.durand@exemple.fr"))
	link(bob)

	if got, want := ids(catalogOf(bob)), []string{id("petit")}; !slices.Equal(got, want) {
		t.Fatalf("catalog of the second user: got %v, want %v", got, want)
	}

	status, raw = complete(bob, id("cadoles/auto"))
	_ = json.Unmarshal(raw, &body)

	if status != http.StatusForbidden || body.Error.Reason != "unavailable" {
		t.Errorf("a model of another user was usable: %d %s", status, raw)
	}

	if len(fake.Calls()) != 1 {
		t.Errorf("the provider was called for a refused model")
	}

	// Unlinked, the first user is back to the link entry at once.
	if status, raw := alice.Raw(http.MethodPost, "/api/llm/"+url.PathEscape(provider.ID)+"/unlink", nil); status >= 300 {
		t.Fatalf("unlink: %d %s", status, raw)
	}

	if entries := catalogOf(alice); len(entries) != 1 || entries[0].ModelID != id("@link") {
		t.Errorf("expected the link entry after unlinking, got %+v", entries)
	}
}

// With an instance key the listing is the same for everybody, and a policy
// that names models one by one shows only those.
func TestLLM_DiscoveredModelsWithInstanceKey(t *testing.T) {
	app := testkit.NewApp(t)
	app.PublishRules(analystRules()...)

	fake := testkit.NewLLM(t)
	fake.Models = func(string) (int, []map[string]any) {
		return http.StatusOK, []map[string]any{{"id": "a"}, {"id": "b"}}
	}

	t.Setenv("LIGHTNESS_TEST_LLM_KEY", "instance-key")

	provider := &model.LLMProvider{
		Name: "Passerelle", Kind: "openai", BaseURL: fake.BaseURL(), AuthMode: model.AuthAPIKey, Enabled: true,
		SecretRef: "env:LIGHTNESS_TEST_LLM_KEY", DiscoverModels: true, DefaultContextWindow: 32000, DefaultMaxOutputTokens: 4000,
	}
	if err := app.Store.SaveProvider(context.Background(), provider); err != nil {
		t.Fatalf("%+v", err)
	}

	app.PublishPolicy("analyst", model.PolicyDocument{Models: model.ListRule{Allow: []string{model.DiscoveredID(provider.ID, "b")}}})

	client := app.Login(testkit.Verified("c.morel@exemple.fr"))

	if got, want := ids(catalogOf(client)), []string{model.DiscoveredID(provider.ID, "b")}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	if listings := fake.Listings(); len(listings) != 1 || listings[0] != "Bearer instance-key" {
		t.Fatalf("the listing did not use the instance key: %v", listings)
	}

	if status, raw := complete(client, model.DiscoveredID(provider.ID, "b")); status != http.StatusOK {
		t.Fatalf("expected a stream, got %d %s", status, raw)
	}

	// The administration lists what the provider gives, the models no
	// policy allows included.
	admin := app.Login(testkit.Verified(testkit.AdminEmail))

	_, raw := admin.Raw(http.MethodGet, "/admin/llm", nil)
	for _, id := range []string{model.DiscoveredID(provider.ID, "a"), model.DiscoveredID(provider.ID, "b")} {
		if !strings.Contains(string(raw), `class="mono">`+id+`</td>`) {
			t.Errorf("the administration does not list %s", id)
		}
	}

	// The policy form offers each of them to add, and the whole provider.
	app.PublishPolicy("admin", model.PolicyDocument{Models: model.ListRule{Allow: []string{model.DiscoveredID(provider.ID, "b")}}})

	_, raw = admin.Raw(http.MethodGet, "/admin/policies/role/admin", nil)
	for _, want := range []string{
		`<option value="passerelle/a">`,
		`name="models_allow_known" value="` + model.DiscoveredID(provider.ID, "b") + `" checked`,
		`<option value="passerelle/*">Tous les modèles découverts`,
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("the policy form lacks %s", want)
		}
	}

	// A name typed is saved as the identifier: renaming the provider changes
	// no rule.
	draft := func() model.ListRule {
		t.Helper()

		saved, err := app.Store.DraftPolicy(context.Background(), model.ScopeRole, "admin")
		if err != nil {
			t.Fatal(err)
		}

		return saved.Document.Models
	}
	admin.Form("/admin/policies/role/admin", url.Values{
		"action": {"save"}, "models_allow_known": {model.DiscoveredID(provider.ID, "b")}, "models_allow_add": {"passerelle/a"}, "models_deny_add": {"passerelle/*"},
	})
	if got := draft(); !slices.Equal(got.Allow, []string{model.DiscoveredID(provider.ID, "b"), model.DiscoveredID(provider.ID, "a")}) || !slices.Equal(got.Deny, []string{model.DiscoveredID(provider.ID, "*")}) {
		t.Errorf("saved %+v", got)
	}
	if _, tried := admin.Raw(http.MethodGet, "/admin/policies/role/admin?test_kind=models&test_id=passerelle/b", nil); !strings.Contains(string(tried), "Autorisé.") {
		t.Error("the test of a request does not know the name of a model")
	}

	if strings.Contains(string(raw), `name="models_allow_known" value="`+model.DiscoveredID(provider.ID, "a")+`"`) {
		t.Errorf("a model the policy does not name shows as allowed")
	}

	// A provider that refuses its key leaves the page up, with a note.
	fake.Models = func(string) (int, []map[string]any) { return http.StatusInternalServerError, nil }
	provider.Name = "Passerelle en panne"
	if err := app.Store.SaveProvider(context.Background(), provider); err != nil {
		t.Fatalf("%+v", err)
	}

	if status, raw := admin.Raw(http.MethodGet, "/admin/llm", nil); status != http.StatusOK || !strings.Contains(string(raw), "pas donné la liste de ses modèles") {
		t.Errorf("the administration answered %d without the note", status)
	}

	// Without the list, the form keeps the model the policy names: saving
	// it again does not drop the grant.
	if _, raw := admin.Raw(http.MethodGet, "/admin/policies/role/admin", nil); !strings.Contains(string(raw), `name="models_allow_known" value="`+model.DiscoveredID(provider.ID, "b")+`" checked`) {
		t.Errorf("the policy form dropped a model the provider no longer lists")
	}

	// The provider stops discovering: its models are gone.
	provider.DiscoverModels = false
	if err := app.Store.SaveProvider(context.Background(), provider); err != nil {
		t.Fatalf("%+v", err)
	}

	if entries := catalogOf(client); len(entries) != 0 {
		t.Errorf("models still listed once discovery is off: %+v", entries)
	}

	if status, _ := complete(client, model.DiscoveredID(provider.ID, "b")); status != http.StatusForbidden {
		t.Errorf("a discovered model was usable once discovery is off: %d", status)
	}
}

// The administration saves the discovery of a provider only when it can
// work, and offers the provider as a whole in the policy editor.
func TestLLM_DiscoveryAdministration(t *testing.T) {
	app := testkit.NewApp(t)
	admin := app.Login(testkit.Verified(testkit.AdminEmail))
	ctx := context.Background()

	t.Setenv("LIGHTNESS_TEST_LLM_KEY", "instance-key")

	form := func(kind, window, output string) url.Values {
		return url.Values{
			"name": {"Passerelle"}, "kind": {kind}, "base_url": {"http://127.0.0.1:1/v1"}, "auth_mode": {"api_key"},
			"secret_ref": {"env:LIGHTNESS_TEST_LLM_KEY"}, "enabled": {"true"}, "discover_models": {"true"},
			"default_context_window": {window}, "default_max_output_tokens": {output},
		}
	}

	for name, values := range map[string]url.Values{
		"no default window":             form("openai", "", ""),
		"output as large as the window": form("openai", "4000", "4000"),
		"a kind without a listing":      form("anthropic", "32000", "4000"),
		"a session header that is the credential": func() url.Values {
			values := form("openai", "32000", "4000")
			values.Set("session_header", "Authorization")

			return values
		}(),
		"a session header that is no header name": func() url.Values {
			values := form("openai", "32000", "4000")
			values.Set("session_header", "x session: 1")

			return values
		}(),
	} {
		admin.Form("/admin/llm/providers", values)

		if providers, _ := app.Store.ListProviders(ctx); len(providers) != 0 {
			t.Fatalf("%s: the provider was saved", name)
		}
	}

	admin.Form("/admin/llm/providers", form("openai", "32000", "4000"))

	providers, err := app.Store.ListProviders(ctx)
	if err != nil || len(providers) != 1 || !providers[0].DiscoverModels || providers[0].DefaultContextWindow != 32000 || providers[0].DefaultMaxOutputTokens != 4000 {
		t.Fatalf("provider not saved with its discovery: %+v, %v", providers, err)
	}

	_, page := admin.Raw(http.MethodGet, "/admin/policies/role/admin", nil)
	if !strings.Contains(string(page), `<option value="`+model.Slug(providers[0].Name)+`/*">`) {
		t.Errorf("the policy editor does not offer the models of the provider as a whole")
	}
}
