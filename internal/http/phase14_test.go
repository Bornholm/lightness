package http_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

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
		"Vue d'ensemble",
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
