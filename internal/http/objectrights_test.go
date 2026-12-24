package http_test

import (
	"context"
	"encoding/json"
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

// The tool of a plugin that works on objects appears with an object the role
// allows and the workspace keeps, and gets those objects and no other.
func TestObjectRights(t *testing.T) {
	plugins := &fakePlugins{calls: map[string]int{}, behave: func(context.Context, string, json.RawMessage) (*service.RemoteResult, error) {
		return &service.RemoteResult{Content: "ok"}, nil
	}}
	plugins.extra = &service.PluginStatus{
		ID: "library", State: service.PluginReady,
		Objects: []settings.ObjectType{{
			ID: "collection", Label: "Collection", Plural: "Collections de documents", ShareWarning: "Le rôle lira des extraits.", AgentField: "description",
			Scopes: []settings.ObjectScope{settings.ScopeInstance},
			Fields: []settings.ObjectField{{Name: "description", Label: "Description", Type: settings.FieldString, Required: true}},
		}},
		Tools: []service.RemoteTool{{
			Name: "library.search", Plugin: "library", Description: "Search the collections.", Input: map[string]any{"type": "object"}, ObjectType: "collection",
			Command: &service.RemoteCommand{Name: "chercher", Description: "Chercher", Argument: "query"},
		}},
	}

	a := newAgentApp(t, 8000, func(opts *httpserver.Options) {
		opts.Conversations.Remote = plugins
		opts.PluginObjects.Plugins = plugins.Plugins
	})

	object := func(name, owner, values string, enabled bool) string {
		o := &model.PluginObject{PluginID: "library", Type: "collection", OwnerID: owner, Name: name, Values: values, Enabled: enabled}
		if err := a.Store.SavePluginObject(t.Context(), o); err != nil {
			t.Fatal(err)
		}

		return o.ID
	}
	valid := `{"description":"x"}`
	quotes, notes := object("Devis", "", valid, true), object("Notes", "", valid, true)
	object("Arrêtée", "", valid, false)
	object("Périmée", "", `{"titre":"x"}`, true)
	private := object("Privée", "bob", valid, true)

	allow := func(rule *model.ListRule) {
		a.PublishPolicy("analyst", model.PolicyDocument{
			Storages: model.ListRule{Allow: []string{a.storage.ID}}, Models: model.ListRule{Allow: []string{a.modelID}},
			Tools: model.ListRule{Allow: allTools}, ServerToolsAgent: model.ListRule{Allow: []string{"library.search"}}, ServerToolsShell: model.ListRule{Allow: []string{"library.search"}},
			Objects: map[string]*model.ListRule{"library/collection": rule},
		})
	}
	// tool returns the description of the tool, empty when it is hidden, and
	// checks that the shell and the conversation agree.
	tool := func() string {
		t.Helper()

		session := a.session4("tab")
		description := ""
		for _, tool := range session.Tools {
			if tool.Spec.Name == "library_search" {
				description = tool.Spec.Description
			}
		}

		_, raw := a.client.Raw(http.MethodGet, "/api/workspaces/"+a.ws+"/session?holder=tab", nil)
		if strings.Contains(string(raw), `"chercher"`) != (description != "") {
			t.Errorf("the command and the tool differ: %q", description)
		}

		return description
	}
	names := func(calls []service.PluginRunObject) string {
		var out []string
		for _, o := range calls {
			out = append(out, o.Name)
		}

		return strings.Join(out, ",")
	}
	call := func(id string) (string, string) {
		t.Helper()

		turn := a.ask("library_search", id)
		status, out := a.invoke(turn, id, false)
		if status != http.StatusOK {
			t.Fatalf("invoke: %d", status)
		}
		last, _ := plugins.last("library.search")
		a.llm.Script(testkit.Reply{Content: "Bien."})
		a.step(turn)

		return out.Message.ToolStatus, names(last.Objects)
	}

	allow(nil)
	if got := tool(); got != "" {
		t.Fatalf("offered without an object: %q", got)
	}

	// Naming the object of somebody gives nothing: it is not one of the instance.
	allow(&model.ListRule{Allow: []string{private}})
	if got := tool(); got != "" {
		t.Fatalf("the object of a user is offered: %q", got)
	}

	allow(&model.ListRule{Allow: []string{model.Wildcard}})
	if got := tool(); !strings.HasSuffix(got, "Available here:\n- \"Devis\": x\n- \"Notes\": x") {
		t.Errorf("description = %q", got)
	}
	if status, got := call("c1"); status != "ok" || got != "Devis,Notes" {
		t.Errorf("call: %s %q", status, got)
	}

	// The user takes one out. One that is not theirs to see changes nothing.
	settingsPage := "/w/" + a.ws + "/settings"
	if _, page := a.client.Raw(http.MethodGet, settingsPage, nil); !strings.Contains(string(page), "Collections de documents") || strings.Contains(string(page), "Privée") || strings.Contains(string(page), "Arrêtée") {
		t.Error("the settings of the workspace do not list the permitted objects only")
	}
	a.client.Form("/w/"+a.ws+"/objects", url.Values{"shown": {quotes, notes, private}, "used": {quotes, private}})
	if _, got := call("c2"); got != "Devis" {
		t.Errorf("after the choice: %q", got)
	}
	workspace, err := a.Store.GetWorkspace(t.Context(), a.ws)
	if err != nil || len(workspace.ExcludedObjects) != 1 || workspace.ExcludedObjects[0] != notes {
		t.Errorf("excluded = %v, %v", workspace.ExcludedObjects, err)
	}

	// The role loses the object while a call waits.
	turn := a.ask("library_search", "c3")
	before := plugins.count("library.search")
	allow(&model.ListRule{Allow: []string{model.Wildcard}, Deny: []string{quotes}})
	if _, out := a.invoke(turn, "c3", false); out.Message.ToolStatus == "ok" || plugins.count("library.search") != before {
		t.Errorf("the call went on: %+v", out.Message)
	}
	a.llm.Script(testkit.Reply{Content: "Je ne peux pas."})
	a.step(turn)

	// The instance denies for everybody.
	a.client.Form("/w/"+a.ws+"/objects", url.Values{"shown": {notes}, "used": {notes}})
	allow(&model.ListRule{Allow: []string{model.Wildcard}})
	a.PublishPolicy("", model.PolicyDocument{Objects: map[string]*model.ListRule{"library/collection": {Deny: []string{quotes}}}})
	if got := tool(); !strings.HasSuffix(got, "Available here:\n- \"Notes\": x") {
		t.Errorf("description = %q", got)
	}

	// The policy form shows the family, and keeps the rule of a plugin that
	// is away.
	admin := a.Login(testkit.Verified(testkit.AdminEmail))
	admin.Form("/admin/roles", url.Values{"name": {"analyst"}})
	form := "/admin/policies/role/analyst"
	if _, page := admin.Raw(http.MethodGet, form, nil); !strings.Contains(string(page), "Le rôle lira des extraits.") || !strings.Contains(string(page), `name="object.library.collection_shown"`) {
		t.Error("the policy form does not show the family")
	}
	rule := func() *model.ListRule {
		draft, err := a.Store.DraftPolicy(t.Context(), model.ScopeRole, "analyst")
		if err != nil {
			t.Fatal(err)
		}

		return draft.Document.Objects["library/collection"]
	}
	admin.Form(form, url.Values{"action": {"save"}})
	if got := rule(); got == nil || len(got.Allow) != 1 {
		t.Errorf("a form without the family erased its rule: %+v", got)
	}
	admin.Form(form, url.Values{"action": {"save"}, "object.library.collection_shown": {"1"}, "object.library.collection_allow_known": {notes}})
	if got := rule(); got == nil || got.Allow[0] != notes {
		t.Errorf("rule = %+v", got)
	}
	admin.Form(form, url.Values{"action": {"save"}, "object.library.collection_shown": {"1"}})
	if got := rule(); got != nil {
		t.Errorf("the rule was not emptied: %+v", got)
	}
}
