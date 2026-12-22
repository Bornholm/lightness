package http_test

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/testkit"
)

func homePage(t *testing.T, client *testkit.Client) string {
	t.Helper()

	status, page := client.Raw(http.MethodGet, "/", nil)
	if status != http.StatusOK {
		t.Fatalf("the home page answered %d", status)
	}

	return string(page)
}

func expectPage(t *testing.T, when, page string, want []string, not ...string) {
	t.Helper()

	for _, text := range want {
		if !strings.Contains(page, text) {
			t.Errorf("%s: the page lacks %q", when, text)
		}
	}

	for _, text := range not {
		if strings.Contains(page, text) {
			t.Errorf("%s: the page shows %q", when, text)
		}
	}
}

func (a *agentApp) example(t *testing.T, spec model.TemplateSpec) {
	t.Helper()

	now := time.Now()
	template := &model.WorkspaceTemplate{Key: "exemple", Name: "Exemple", Spec: spec, UpdatedAt: now, PublishedAt: &now}

	if err := a.Store.PublishTemplate(t.Context(), template); err != nil {
		t.Fatalf("%+v", err)
	}
}

func (a *agentApp) allowTemplates() {
	a.PublishPolicy("analyst", model.PolicyDocument{
		Storages:  model.ListRule{Allow: []string{a.storage.ID}},
		Models:    model.ListRule{Allow: []string{a.modelID}},
		Templates: model.ListRule{Allow: []string{model.Wildcard}},
		Tools:     model.ListRule{Allow: allTools},
	})
}

// A new user goes from an empty page to a first answer: the list ticks what
// they really did, the example workspace needs one click, and the list goes
// once all is done.
func TestOnboarding_FirstSteps(t *testing.T) {
	a := newAgentApp(t, 32000)
	a.allowTemplates()
	a.example(t, model.TemplateSpec{
		Files: []model.TemplateFile{{Path: "notes.md", Content: "Bonjour\n"}}, Starters: []string{"Que contient notes.md ?"},
	})

	admin := a.Login(testkit.Verified(testkit.AdminEmail))
	bob := a.Login(testkit.Verified("bob@exemple.fr"))

	expectPage(t, "first sign-in", homePage(t, bob), []string{"Premiers pas", "0 sur 4", "Créer un workspace", `id="nouveau-workspace"`}, "workspace d'exemple", "Relier votre compte")

	// Nobody chose an example yet: the request is refused in words.
	bob.Form("/onboarding/example", nil)
	expectPage(t, "no example", homePage(t, bob), []string{"0 sur 4"})

	// Only an administrator chooses it, among the templates that exist.
	bob.Form("/admin/templates/example", url.Values{"key": {"exemple"}})
	expectPage(t, "chosen by a user", homePage(t, bob), nil, "workspace d'exemple")

	admin.Form("/admin/templates/example", url.Values{"key": {"inconnu"}})
	if key, _ := a.Store.InstanceSetting(t.Context(), model.SettingExampleTemplate); key != "" {
		t.Errorf("an unknown template became the example: %q", key)
	}

	admin.Form("/admin/templates/example", url.Values{"key": {"exemple"}})
	expectPage(t, "an example", homePage(t, bob), []string{"Créer un workspace d'exemple"})

	res := bob.Form("/onboarding/example", nil)

	id := strings.TrimPrefix(res.Request.URL.Path, "/w/")
	if location := res.Header.Get("Location"); location != "" {
		id = strings.TrimPrefix(strings.SplitN(location, "?", 2)[0], "/w/")
	}

	id, _, _ = strings.Cut(id, "/")

	workspace, err := a.Store.GetWorkspace(t.Context(), id)
	if err != nil {
		t.Fatalf("the example workspace %q: %+v", id, err)
	}

	if workspace.Name != "Mon premier workspace" || workspace.ModelID != a.modelID || workspace.StorageID != a.storage.ID || workspace.TemplateKey != "exemple" {
		t.Errorf("the example workspace: %+v", workspace)
	}

	expectPage(t, "after the example", homePage(t, bob), []string{"2 sur 4", "Ouvrir « Mon premier workspace »"}, "Créer un workspace d'exemple")

	// The page reports what only it sees, and nothing else.
	for step, want := range map[string]int{"tour": http.StatusNoContent, "file": http.StatusNoContent, "message": http.StatusBadRequest, "": http.StatusBadRequest} {
		if status, _ := bob.Raw(http.MethodPost, "/api/onboarding/steps", map[string]string{"step": step}); status != want {
			t.Errorf("reporting %q answered %d, expected %d", step, status, want)
		}
	}

	expectPage(t, "after a file", homePage(t, bob), []string{"3 sur 4"})

	// The suggested questions go with an empty conversation.
	var session struct {
		Starters []string `json:"starters"`
	}

	bob.JSON(http.MethodGet, "/api/workspaces/"+id+"/session?holder=tab", nil, &session)
	if !slices.Equal(session.Starters, []string{"Que contient notes.md ?"}) {
		t.Errorf("starters: %q", session.Starters)
	}

	if status, body := bob.Raw(http.MethodPost, "/api/workspaces/"+id+"/turns", map[string]string{"content": "Bonjour", "holder": "tab"}); status != http.StatusCreated {
		t.Fatalf("the turn answered %d: %s", status, body)
	}

	bob.JSON(http.MethodGet, "/api/workspaces/"+id+"/session?holder=tab", nil, &session)
	if len(session.Starters) != 0 {
		t.Errorf("a conversation that started still suggests %q", session.Starters)
	}

	expectPage(t, "all done", homePage(t, bob), []string{"Revoir les premiers pas"}, "4 sur 4")

	// Asked for, the list comes back complete, until it is hidden.
	bob.Form("/onboarding/recall", nil)
	expectPage(t, "recalled", homePage(t, bob), []string{"4 sur 4"}, "Revoir les premiers pas")
	bob.Form("/onboarding/hide", nil)
	expectPage(t, "hidden", homePage(t, bob), []string{"Revoir les premiers pas"}, "4 sur 4")

	// The administrator makes the user start over.
	users, _ := a.Store.ListUsers(t.Context())
	i := slices.IndexFunc(users, func(u model.User) bool { return u.Email == "bob@exemple.fr" })

	bob.Form("/admin/users/first-steps", url.Values{"id": {users[i].ID}})
	expectPage(t, "reset by a user", homePage(t, bob), []string{"Revoir les premiers pas"})
	admin.Form("/admin/users/first-steps", url.Values{"id": {users[i].ID}})
	expectPage(t, "reset", homePage(t, bob), []string{"0 sur 4"})

	// The name of a second example is numbered.
	bob.Form("/onboarding/example", nil)

	workspaces, _ := a.Store.ListWorkspaces(t.Context(), users[i].ID)
	if !slices.ContainsFunc(workspaces, func(w model.Workspace) bool { return w.Name == "Mon premier workspace 2" }) {
		t.Errorf("the second example has no name of its own: %+v", workspaces)
	}
}

// The example is not offered when it could not be created.
func TestOnboarding_ExampleWithoutItsDependency(t *testing.T) {
	a := newAgentApp(t, 32000)
	a.allowTemplates()
	a.example(t, model.TemplateSpec{Dependencies: []model.TemplateDependency{{Kind: model.ResourceExtension, ID: "absente", Required: true}}})

	if err := a.Store.SaveInstanceSetting(t.Context(), model.SettingExampleTemplate, "exemple"); err != nil {
		t.Fatalf("%+v", err)
	}

	bob := a.Login(testkit.Verified("bob@exemple.fr"))
	expectPage(t, "a missing extension", homePage(t, bob), []string{"0 sur 4", "Remplir le formulaire"}, "Créer un workspace d'exemple")
}

// Without a storage, nor the right to add one, the list would lead nowhere.
func TestOnboarding_NoStorage(t *testing.T) {
	a := newAgentApp(t, 32000)
	a.PublishPolicy("analyst", model.PolicyDocument{Models: model.ListRule{Allow: []string{a.modelID}}})

	bob := a.Login(testkit.Verified("bob@exemple.fr"))
	expectPage(t, "no storage", homePage(t, bob), []string{"aucun emplacement de stockage"}, "premiers pas", "Premiers pas")
}

// Two steps come first when nothing else is possible before them: a storage
// location of one's own, and an account to link. They tick once done.
func TestOnboarding_WhatBlocksComesFirst(t *testing.T) {
	a := newPersonalApp(t)
	alice := a.Login(testkit.Verified("alice@exemple.fr"))

	users, err := a.Store.ListUsers(t.Context())
	if err != nil || len(users) != 1 {
		t.Fatalf("users: %d, %+v", len(users), err)
	}

	provider := &model.LLMProvider{Name: "Forge", Kind: "openai", BaseURL: "http://127.0.0.1:1", AuthMode: model.AuthUserToken, Enabled: true}
	if err := a.Store.SaveProvider(t.Context(), provider); err != nil {
		t.Fatalf("%+v", err)
	}

	m := &model.LLMModel{ProviderID: provider.ID, Name: "m1", Label: "m1", ContextWindow: 32000, MaxOutputTokens: 4000, Enabled: true}
	if err := a.Store.SaveModel(t.Context(), m); err != nil {
		t.Fatalf("%+v", err)
	}

	a.PublishPolicy("analyst", model.PolicyDocument{
		Storages: model.ListRule{Allow: []string{model.PersonalStorages}}, Models: model.ListRule{Allow: []string{m.ID}},
	})

	expectPage(t, "nothing yet", homePage(t, alice), []string{"0 sur 6", "Vos workspaces y rangent leurs fichiers", "Relier votre compte"}, "/llm/"+provider.ID+"/link")

	location := &model.StorageLocation{Name: "Mon disque", Kind: "webdav", OwnerID: users[0].ID, Enabled: true}
	if err := a.Store.SaveStorage(t.Context(), location); err != nil {
		t.Fatalf("%+v", err)
	}

	expectPage(t, "a storage", homePage(t, alice), []string{"1 sur 6", "/llm/" + provider.ID + "/link", "votre compte chez « Forge »"}, "Vos workspaces y rangent leurs fichiers")

	if err := a.Store.SaveUserToken(t.Context(), &model.UserProviderToken{UserID: users[0].ID, ProviderID: provider.ID, AccessToken: []byte("x")}); err != nil {
		t.Fatalf("%+v", err)
	}

	expectPage(t, "an account", homePage(t, alice), []string{"2 sur 6", "Remplir le formulaire"}, "/llm/"+provider.ID+"/link")
}
