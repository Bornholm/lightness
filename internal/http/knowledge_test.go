package http_test

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/bornholm/lightness/internal/adapter/knowledge"
	"github.com/bornholm/lightness/internal/adapter/storage/local"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/service"
	httpserver "github.com/bornholm/lightness/internal/http"
	"github.com/bornholm/lightness/internal/testkit"
)

type knowledgeApp struct {
	*testkit.App
	knowledge *service.Knowledge
	shared    *model.StorageLocation
}

// newKnowledgeApp starts an application with the knowledge bases, an
// administered location for their files, and analysts whose role grants the
// given knowledge rule.
func newKnowledgeApp(t *testing.T, rule model.ListRule) *knowledgeApp {
	t.Helper()

	engine, err := knowledge.Open(context.Background(), knowledge.Config{Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("%+v", err)
	}
	t.Cleanup(func() { _ = engine.Close() })

	a := &knowledgeApp{}

	a.App = testkit.NewApp(t, func(_ *testkit.App, opts *httpserver.Options) {
		opts.Knowledge.Engine = engine
		a.knowledge = opts.Knowledge
	})

	a.shared = &model.StorageLocation{Name: "Stockage partagé", Kind: local.Kind, Config: map[string]string{"root": t.TempDir()}, Enabled: true}
	if err := a.Store.SaveStorage(t.Context(), a.shared); err != nil {
		t.Fatalf("%+v", err)
	}

	a.PublishRules(analystRules()...)
	a.PublishPolicy("analyst", model.PolicyDocument{Knowledge: rule, Storages: model.ListRule{Allow: []string{a.shared.ID}}})

	return a
}

func (a *knowledgeApp) drain(t *testing.T) {
	t.Helper()

	for range 100 {
		ran, err := a.knowledge.RunOnce(context.Background())
		if err != nil {
			t.Fatalf("%+v", err)
		}
		if !ran {
			return
		}
	}

	t.Fatal("the tasks never end")
}

// baseNamed returns the base of an owner, "" for the administered ones, by
// name.
func (a *knowledgeApp) baseNamed(t *testing.T, ownerEmail, name string) *model.KnowledgeBase {
	t.Helper()

	owner := ""
	if ownerEmail != "" {
		owner = a.userID(t, ownerEmail)
	}

	bases, err := a.Store.ListKnowledgeBases(t.Context(), owner)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	for _, base := range bases {
		if base.Name == name {
			return &base
		}
	}

	t.Fatalf("no base %q for %q", name, ownerEmail)

	return nil
}

func (a *knowledgeApp) userID(t *testing.T, email string) string {
	t.Helper()

	users, err := a.Store.ListUsers(t.Context())
	if err != nil {
		t.Fatalf("%+v", err)
	}

	for _, user := range users {
		if user.Email == email {
			return user.ID
		}
	}

	t.Fatalf("no user %s", email)

	return ""
}

func deposit(t *testing.T, client *testkit.Client, baseID, name, content string) (int, string) {
	t.Helper()

	res := client.Do(http.MethodPut, "/api/knowledge/bases/"+baseID+"/files?name="+url.QueryEscape(name), "application/octet-stream", strings.NewReader(content))
	defer res.Body.Close()

	body, _ := io.ReadAll(res.Body)

	return res.StatusCode, string(body)
}

// K-01: an administrator builds a base from deposited files. Nobody else
// reaches it from the pages or the API.
func TestK01_AdministeredBase(t *testing.T) {
	a := newKnowledgeApp(t, model.ListRule{Allow: []string{model.Wildcard}})

	admin := a.Login(testkit.Verified(testkit.AdminEmail))
	alice := a.Login(testkit.Verified("alice@exemple.fr"))

	res := admin.Form("/admin/knowledge", url.Values{"name": {"Procédures"}, "description": {"Les procédures internes."}, "storage": {a.shared.ID}})
	if res.StatusCode != http.StatusOK || res.Request.URL.Query().Get("kind") != "ok" {
		t.Fatalf("creation: %d %s", res.StatusCode, flashOf(res))
	}

	base := a.baseNamed(t, "", "Procédures")

	if status, body := deposit(t, admin, base.ID, "guide.md", "# Guide\n\nLancez zanzibar.\n"); status != http.StatusOK {
		t.Fatalf("deposit: %d %s", status, body)
	}

	if status, body := deposit(t, admin, base.ID, "photo.png", "x"); status != http.StatusUnprocessableEntity || !strings.Contains(body, "Formats acceptés") {
		t.Fatalf("unsupported deposit: %d %s", status, body)
	}

	a.drain(t)

	status, html := page(t, admin, "/admin/knowledge/"+base.ID)
	if status != http.StatusOK || !strings.Contains(html, "guide.md") || !strings.Contains(html, "Indexé") {
		t.Fatalf("base page: %d\n%s", status, html)
	}

	// The policy form names the base.
	if _, html := page(t, admin, "/admin/policies/instance"); !strings.Contains(html, "Procédures") || !strings.Contains(html, "Bases personnelles") {
		t.Fatal("the policy form does not offer the base")
	}

	// An analyst reaches neither its page nor its files.
	if status, _ := page(t, alice, "/admin/knowledge/"+base.ID); status != http.StatusNotFound {
		t.Fatalf("the page of an administered base answered %d to an analyst", status)
	}

	if status, _ := page(t, alice, "/knowledge/"+base.ID); status != http.StatusNotFound {
		t.Fatalf("an administered base opened as a personal one: %d", status)
	}

	if status, _ := deposit(t, alice, base.ID, "a.md", "# A"); status != http.StatusNotFound {
		t.Fatalf("an analyst deposited in an administered base: %d", status)
	}

	// Without the token of the session, nothing is deposited.
	token := admin.CSRF
	admin.CSRF = ""
	if status, _ := deposit(t, admin, base.ID, "b.md", "# B"); status != http.StatusForbidden {
		t.Fatalf("a deposit without CSRF token: %d", status)
	}
	admin.CSRF = token

	res = admin.Form("/admin/knowledge/"+base.ID+"/delete", nil)
	if res.Request.URL.Path != "/admin/knowledge" || res.Request.URL.Query().Get("kind") != "ok" {
		t.Fatalf("deletion: %s %s", res.Request.URL.Path, flashOf(res))
	}

	if status, _ := page(t, admin, "/admin/knowledge/"+base.ID); status != http.StatusNotFound {
		t.Fatalf("a deleted base opens: %d", status)
	}
}

// K-02: a personal base serves its owner only. The wildcard does not grant
// personal bases.
func TestK02_PersonalBase(t *testing.T) {
	a := newKnowledgeApp(t, model.ListRule{Allow: []string{model.Wildcard}})

	alice := a.Login(testkit.Verified("alice@exemple.fr"))

	if _, html := page(t, alice, "/knowledge"); !strings.Contains(html, "Bases personnelles non autorisées") {
		t.Fatal("the page does not say the role refuses personal bases")
	}

	res := alice.Form("/knowledge", url.Values{"name": {"Mes notes"}})
	if res.Request.URL.Query().Get("kind") != "danger" {
		t.Fatalf("a base was created without the right: %s", flashOf(res))
	}

	a.PublishPolicy("analyst", model.PolicyDocument{Knowledge: model.ListRule{Allow: []string{model.PersonalKnowledge}}})

	res = alice.Form("/knowledge", url.Values{"name": {"Mes notes"}})
	if res.Request.URL.Query().Get("kind") != "ok" {
		t.Fatalf("creation: %s", flashOf(res))
	}

	base := a.baseNamed(t, "alice@exemple.fr", "Mes notes")

	if status, html := page(t, alice, "/knowledge/"+base.ID); status != http.StatusOK || !strings.Contains(html, "suit seulement des workspaces") {
		t.Fatalf("base page: %d", status)
	}

	// A base without a location takes no file.
	if status, body := deposit(t, alice, base.ID, "a.md", "# A"); status != http.StatusUnprocessableEntity || !strings.Contains(body, "ne garde pas de fichiers") {
		t.Fatalf("deposit in a base without location: %d %s", status, body)
	}

	// An administered location is not for a personal base.
	res = alice.Form("/knowledge", url.Values{"name": {"Autre"}, "storage": {a.shared.ID}})
	if res.Request.URL.Query().Get("kind") != "danger" {
		t.Fatalf("a personal base on an administered location: %s", flashOf(res))
	}

	bob := a.Login(testkit.Verified("bob@exemple.fr"))
	admin := a.Login(testkit.Verified(testkit.AdminEmail))

	for who, client := range map[string]*testkit.Client{"bob": bob, "admin": admin} {
		for _, path := range []string{"/knowledge/" + base.ID, "/admin/knowledge/" + base.ID} {
			if status, _ := page(t, client, path); status != http.StatusNotFound {
				t.Fatalf("%s opened %s: %d", who, path, status)
			}
		}

		if status, _ := deposit(t, client, base.ID, "a.md", "# A"); status != http.StatusNotFound {
			t.Fatalf("%s deposited in the base of alice: %d", who, status)
		}

		res := client.Form("/knowledge/"+base.ID+"/delete", nil)
		if res.StatusCode != http.StatusNotFound {
			t.Fatalf("%s deleted the base of alice: %d", who, res.StatusCode)
		}
	}

	if _, html := page(t, bob, "/knowledge"); strings.Contains(html, "Mes notes") {
		t.Fatal("bob sees the base of alice")
	}

	// Without the right, alice still sees and deletes what she owns.
	a.PublishPolicy("analyst", model.PolicyDocument{})

	if status, html := page(t, alice, "/knowledge"); status != http.StatusOK || !strings.Contains(html, "Mes notes") {
		t.Fatalf("alice no longer sees her base: %d", status)
	}

	res = alice.Form("/knowledge/"+base.ID+"/delete", nil)
	if res.Request.URL.Query().Get("kind") != "ok" {
		t.Fatalf("alice cannot delete her base: %s", flashOf(res))
	}
}

// K-03 through the pages: a base follows a folder of a workspace of its
// owner, which nobody else can name.
func TestK03_FollowAWorkspace(t *testing.T) {
	a := newKnowledgeApp(t, model.ListRule{Allow: []string{model.PersonalKnowledge}})

	alice := a.Login(testkit.Verified("alice@exemple.fr"))
	bob := a.Login(testkit.Verified("bob@exemple.fr"))

	ws := createWorkspace(t, alice, a.shared.ID, "Documentation")
	theirs := createWorkspace(t, bob, a.shared.ID, "Chez bob")
	publishAs(t, alice, ws, map[string]string{"docs/guide.md": "# Guide\n\nLancez zanzibar.\n", "brouillon.md": "# Brouillon\n\nquetzal\n"})

	if res := alice.Form("/knowledge", url.Values{"name": {"Docs"}}); res.Request.URL.Query().Get("kind") != "ok" {
		t.Fatalf("creation: %s", flashOf(res))
	}
	base := a.baseNamed(t, "alice@exemple.fr", "Docs")
	target := "/knowledge/" + base.ID

	if _, html := page(t, alice, target); !strings.Contains(html, "Documentation") || strings.Contains(html, "Chez bob") {
		t.Fatal("the page does not offer exactly the workspaces of alice")
	}

	if res := alice.Form(target+"/sources", url.Values{"workspace": {theirs}}); res.Request.URL.Query().Get("kind") != "danger" {
		t.Fatalf("alice follows the workspace of bob: %s", flashOf(res))
	}

	if res := alice.Form(target+"/sources", url.Values{"workspace": {ws}, "prefix": {"docs"}, "suffixes": {"md"}}); res.Request.URL.Query().Get("kind") != "ok" {
		t.Fatalf("follow: %s", flashOf(res))
	}
	a.drain(t)

	sources, err := a.Store.ListKnowledgeSources(t.Context(), base.ID)
	if err != nil || len(sources) != 1 {
		t.Fatalf("sources = %v, %v", sources, err)
	}
	source := sources[0]

	_, html := page(t, alice, target)
	if !strings.Contains(html, "docs/guide.md") || strings.Contains(html, "brouillon.md") || !strings.Contains(html, "Workspace « Documentation »") {
		t.Fatal("the page does not show the document of the folder")
	}

	// A publication is read once the delay has passed, or at once on
	// demand.
	publishAs(t, alice, ws, map[string]string{"docs/faq.md": "# FAQ\n\ncapybara\n"})

	if res := alice.Form(target+"/sources/sync", url.Values{"source": {source.ID}}); res.Request.URL.Query().Get("kind") != "ok" {
		t.Fatalf("sync: %s", flashOf(res))
	}
	a.drain(t)

	if _, html := page(t, alice, target); !strings.Contains(html, "docs/faq.md") {
		t.Fatal("the synchronisation did not read the new file")
	}

	// Bob reaches neither the base nor its sources.
	for _, path := range []string{"/sources", "/sources/sync", "/sources/delete"} {
		if res := bob.Form(target+path, url.Values{"source": {source.ID}, "workspace": {theirs}}); res.StatusCode != http.StatusNotFound {
			t.Fatalf("bob reached %s: %d", path, res.StatusCode)
		}
	}

	if res := alice.Form(target+"/sources/delete", url.Values{"source": {source.ID}}); res.Request.URL.Query().Get("kind") != "ok" {
		t.Fatalf("unfollow: %s", flashOf(res))
	}
	a.drain(t)

	documents, err := a.Store.ListKnowledgeDocuments(t.Context(), base.ID)
	if err != nil || len(documents) != 0 {
		t.Fatalf("documents left: %v, %v", documents, err)
	}
}
