package http_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/testkit"
)

func adminPage(t *testing.T, c *testkit.Client, path string) string {
	t.Helper()

	status, body := c.Raw(http.MethodGet, path, nil)
	if status != http.StatusOK {
		t.Fatalf("GET %s: %d", path, status)
	}

	return string(body)
}

// The overview lists the draft that waits, the navigation marks it, and
// the go-to dialog knows the role. The publication empties the list.
func TestAdminOverview(t *testing.T) {
	app := testkit.NewApp(t)
	admin := app.Login(testkit.Verified(testkit.AdminEmail))

	if res := admin.Form("/admin/roles", url.Values{"name": {"analyst"}}); res.StatusCode != http.StatusOK {
		t.Fatalf("role creation failed: %d", res.StatusCode)
	}

	if res := admin.Form("/admin/policies/role/analyst", url.Values{"action": {"save"}, "models_allow": {"*"}}); res.StatusCode != http.StatusOK {
		t.Fatalf("draft failed: %d", res.StatusCode)
	}

	body := adminPage(t, admin, "/admin")
	for _, want := range []string{
		"Vue d&#39;ensemble",
		"Politique du rôle analyst : brouillon v1 non publié",
		`href="/admin/policies/role/analyst"`,
		"Mise en route",
		`<span class="nav-badge warn">`,
		`data-goto-url="/admin/policies/role/analyst"`,
		"a créé un rôle",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the overview lacks %q", want)
		}
	}

	if res := admin.Form("/admin/policies/role/analyst", url.Values{"action": {"publish"}, "models_allow": {"*"}}); res.StatusCode != http.StatusOK {
		t.Fatalf("publication failed: %d", res.StatusCode)
	}

	body = adminPage(t, admin, "/admin")
	if strings.Contains(body, "brouillon v1 non publié") {
		t.Errorf("a published draft still waits")
	}

	if !strings.Contains(body, "a publié une politique") {
		t.Errorf("the publication is not among the recent changes")
	}

}

// The policy editor: pills kept, identifiers added, limits in their unit,
// the changes since the published version, a request tried against both
// versions, a draft dropped and an older version restored.
func TestAdminPolicyEditor(t *testing.T) {
	app := testkit.NewApp(t)
	admin := app.Login(testkit.Verified(testkit.AdminEmail))

	if res := admin.Form("/admin/roles", url.Values{"name": {"analyst"}}); res.StatusCode != http.StatusOK {
		t.Fatalf("role creation failed: %d", res.StatusCode)
	}

	const path = "/admin/policies/role/analyst"

	publish := url.Values{"action": {"publish"}, "shell_commands_allow_add": {"ls, cat"}, "script_timeout_s": {"2.5"}, "max_output_kib": {"64"}}
	if res := admin.Form(path, publish); res.StatusCode != http.StatusOK {
		t.Fatalf("publication failed: %d", res.StatusCode)
	}

	published, err := app.Store.PublishedPolicy(t.Context(), "role", "analyst")
	if err != nil {
		t.Fatalf("%+v", err)
	}

	doc := published.Document
	if got := doc.ShellCommands.Allow; len(got) != 2 || got[0] != "ls" || got[1] != "cat" {
		t.Errorf("allow: %v", got)
	}

	if doc.Limits.ScriptTimeoutMs != 2500 || doc.Limits.MaxOutputBytes != 64<<10 {
		t.Errorf("limits: %+v", doc.Limits)
	}

	// The draft drops cat, keeps ls, forbids curl and raises the timeout.
	draft := url.Values{"action": {"save"}, "shell_commands_allow_known": {"ls"}, "shell_commands_deny_add": {"curl"}, "script_timeout_s": {"30"}, "max_output_kib": {"64"}}
	if res := admin.Form(path, draft); res.StatusCode != http.StatusOK {
		t.Fatalf("draft failed: %d", res.StatusCode)
	}

	body := adminPage(t, admin, path+"?test_kind=shell_commands&test_id=cat")
	for _, want := range []string{
		"Changements depuis v1",
		"n&#39;autorise plus cat",
		"interdit curl",
		"Délai d&#39;un script : 2.5 s → 30 s",
		"Brouillon v2",
		"Refusé : le rôle ne l&#39;autorise pas.",
		"Autorisé.",
		`name="script_timeout_s" value="30"`,
		"Publier v2",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the editor lacks %q", want)
		}
	}

	if res := admin.Form(path+"/discard", url.Values{}); res.StatusCode != http.StatusOK {
		t.Fatalf("discard failed: %d", res.StatusCode)
	}

	if _, err := app.Store.DraftPolicy(t.Context(), "role", "analyst"); err == nil {
		t.Errorf("the draft survived its discard")
	}

	// A second publication, then the first restored into a draft.
	publish.Set("shell_commands_allow_add", "ls")
	if res := admin.Form(path, publish); res.StatusCode != http.StatusOK {
		t.Fatalf("second publication failed: %d", res.StatusCode)
	}

	if res := admin.Form(path+"/restore", url.Values{"version": {"1"}}); res.StatusCode != http.StatusOK {
		t.Fatalf("restore failed: %d", res.StatusCode)
	}

	restored, err := app.Store.DraftPolicy(t.Context(), "role", "analyst")
	if err != nil || restored.Version != 3 || len(restored.Document.ShellCommands.Allow) != 2 {
		t.Fatalf("restored: %+v, %+v", restored, err)
	}

	if !strings.Contains(adminPage(t, admin, "/admin/audit"), "policy.restore") {
		t.Errorf("the restore is not in the journal")
	}
}

// The provider page: a tab saves its own fields only, the connection test
// asks the provider, a failure shows in the list and the navigation, and
// « Déclarer » fills the form with what the provider says.
func TestAdminLLMProvider(t *testing.T) {
	app := testkit.NewApp(t)
	admin := app.Login(testkit.Verified(testkit.AdminEmail))

	fake := testkit.NewLLM(t)
	fake.Models = func(string) (int, []map[string]any) {
		return http.StatusOK, []map[string]any{{"id": "grand", "context_length": 64000}, {"id": "petit"}}
	}

	t.Setenv("LIGHTNESS_TEST_LLM_KEY", "instance-key")

	provider := &model.LLMProvider{
		Name: "Passerelle", Kind: "openai", BaseURL: fake.BaseURL(), AuthMode: model.AuthAPIKey, Enabled: true,
		SecretRef: "env:LIGHTNESS_TEST_LLM_KEY", DiscoverModels: true, DefaultContextWindow: 32000, DefaultMaxOutputTokens: 4000,
	}
	if err := app.Store.SaveProvider(t.Context(), provider); err != nil {
		t.Fatalf("%+v", err)
	}

	page := "/admin/llm?provider=" + provider.ID

	// A provider never asked proves no model: the setup step waits.
	if body := adminPage(t, admin, "/admin"); !strings.Contains(body, `Un fournisseur LLM et un modèle</a> <span class="sr-only">(à faire)`) {
		t.Errorf("the setup counts a provider never listed")
	}

	if res := admin.Form("/admin/llm/providers", url.Values{"id": {provider.ID}, "section": {"advanced"}, "session_header": {"x-session"}}); res.StatusCode != http.StatusOK {
		t.Fatalf("advanced save failed: %d", res.StatusCode)
	}

	saved, err := app.Store.GetProvider(t.Context(), provider.ID)
	if err != nil || saved.SessionHeader != "x-session" || saved.Name != "Passerelle" || !saved.DiscoverModels || saved.SecretRef == "" {
		t.Fatalf("a tab changed more than its fields: %+v, %+v", saved, err)
	}

	res := admin.Form("/admin/llm/providers/test", url.Values{"id": {provider.ID}})
	if res.StatusCode != http.StatusOK || !strings.Contains(res.Request.URL.RawQuery, "Connexion+r%C3%A9ussie") {
		t.Fatalf("the test did not succeed: %d %s", res.StatusCode, res.Request.URL)
	}

	if body := adminPage(t, admin, "/admin"); !strings.Contains(body, `Un fournisseur LLM et un modèle</a> <span class="sr-only">(fait)`) {
		t.Errorf("the setup misses a provider that lists models")
	}

	body := adminPage(t, admin, page+"&declare=grand")
	for _, want := range []string{
		`aria-current="page">Modèles`,
		"Découverts chez le fournisseur",
		`name="name" value="grand"`,
		`name="context_window" value="64000"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the provider page lacks %q", want)
		}
	}

	// The provider refuses: the test says so, the list and the navigation too.
	fake.Models = func(string) (int, []map[string]any) { return http.StatusUnauthorized, nil }

	res = admin.Form("/admin/llm/providers/test", url.Values{"id": {provider.ID}})
	if !strings.Contains(res.Request.URL.RawQuery, "kind=danger") {
		t.Fatalf("a refused test did not fail: %s", res.Request.URL)
	}

	body = adminPage(t, admin, page+"&tab=connection")
	for _, want := range []string{`class="dot error"`, "1 erreur", `name="section" value="connection"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the failing provider page lacks %q", want)
		}
	}
}

// The journal filters on a group and a text, counts each group, opens an
// entry with those of its operation, and exports what it selects as CSV,
// a cell that would read as a formula quoted.
func TestAdminAudit(t *testing.T) {
	app := testkit.NewApp(t)
	admin := app.Login(testkit.Verified(testkit.AdminEmail))
	now := time.Now()

	for _, e := range []model.AuditEntry{
		{ID: "e1", Action: "tool.invoke", Target: "web_search", Decision: "declined", Status: "refused", CorrelationID: "op-1", StartedAt: now.Add(-time.Minute)},
		{ID: "e2", Action: "tool.shell", Target: "=cmd()", Decision: "allowed", Status: "failed", CorrelationID: "op-1", StartedAt: now.Add(-2 * time.Minute)},
		{ID: "e3", Action: "llm.provider.save", Target: "p-1", Decision: "allowed", Status: "ok", StartedAt: now.Add(-3 * time.Minute)},
		{ID: "e5", Actor: "=HYPERLINK(1)", Action: "tool.shell", Target: "pwd", Decision: "allowed", Status: "ok", CorrelationID: "op-1", StartedAt: now.Add(-4 * time.Minute)},
		{ID: "e4", Action: "tool.shell", Target: "ls", Decision: "allowed", Status: "ok", StartedAt: now.Add(-40 * 24 * time.Hour)},
	} {
		if err := app.Store.AppendAudit(t.Context(), &e); err != nil {
			t.Fatalf("%+v", err)
		}
	}

	body := adminPage(t, admin, "/admin/audit?category=denied&entry=e1")
	for _, want := range []string{
		`aria-current="page">Refusées <span class="count">1</span>`,
		`Toutes <span class="count">4</span>`,
		"Refusé par l&#39;utilisateur",
		"Même opération",
		`href="/admin/audit?category=denied&amp;entry=e2"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the journal lacks %q", want)
		}
	}

	if strings.Contains(body, "llm.provider.save</span>") {
		t.Errorf("the refusals list a change of configuration")
	}

	if status, _ := admin.Raw(http.MethodGet, "/admin/audit?before=missing", nil); status != http.StatusNotFound {
		t.Errorf("an unknown cursor gave %d", status)
	}

	if body := adminPage(t, admin, "/admin/audit?period=all&q=ls"); !strings.Contains(body, `title="ls"`) {
		t.Errorf("a search over the whole period misses an old entry")
	}

	status, raw := admin.Raw(http.MethodGet, "/admin/audit?q=op-1&format=csv", nil)
	csv := string(raw)
	if status != http.StatusOK || !strings.HasPrefix(csv, "date,actor_id") || !strings.Contains(csv, ",'=cmd(),") || !strings.Contains(csv, ",'=HYPERLINK(1),") || strings.Contains(csv, "llm.provider.save") {
		t.Errorf("unexpected export %d:\n%s", status, csv)
	}
}
