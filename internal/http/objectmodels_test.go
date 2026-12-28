package http_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
	httpserver "github.com/bornholm/lightness/internal/http"
	"github.com/bornholm/lightness/internal/testkit"
	"github.com/bornholm/lightness/sdk/plugin/settings"
	"github.com/pkg/errors"
)

type objectsOut struct {
	Workspace struct {
		ModelID string `json:"model_id"`
	} `json:"workspace"`
	Objects struct {
		Kinds []struct {
			Label   string `json:"label"`
			Objects []struct {
				ID         string `json:"id"`
				Used       bool   `json:"used"`
				Restricted bool   `json:"restricted"`
			} `json:"objects"`
		} `json:"kinds"`
		Held []string `json:"held"`
	} `json:"objects"`
	Models []struct {
		ID string `json:"id"`
	} `json:"models"`
}

func (o objectsOut) models() string {
	var ids []string
	for _, m := range o.Models {
		ids = append(ids, m.ID)
	}

	return strings.Join(ids, ",")
}

func (o objectsOut) used(id string) bool {
	for _, kind := range o.Objects.Kinds {
		for _, object := range kind.Objects {
			if object.ID == id {
				return object.Used
			}
		}
	}

	return false
}

// modelApp is an application with two models, and a collection kept to the
// second one besides an open one.
type modelApp struct {
	*agentApp
	plugins      *fakePlugins
	safe         string
	open, secret *model.PluginObject
}

func newModelApp(t *testing.T) *modelApp {
	t.Helper()

	plugins := &fakePlugins{calls: map[string]int{}, behave: func(context.Context, string, json.RawMessage) (*service.RemoteResult, error) {
		return &service.RemoteResult{Content: "extrait confidentiel"}, nil
	}}
	plugins.extra = &service.PluginStatus{
		ID: "library", State: service.PluginReady,
		Objects: []settings.ObjectType{{
			ID: "collection", Label: "Collection", Plural: "Collections de documents", Scopes: []settings.ObjectScope{settings.ScopeInstance},
			Fields: []settings.ObjectField{{Name: "description", Label: "Description", Type: settings.FieldString}},
		}},
		Tools: []service.RemoteTool{{
			Name: "library.search", Plugin: "library", Description: "Search.", Input: map[string]any{"type": "object"}, ObjectType: "collection",
			Command: &service.RemoteCommand{Name: "chercher", Description: "Chercher", Argument: "query", Prompt: true},
		}},
	}

	a := &modelApp{plugins: plugins, agentApp: newAgentApp(t, 8000, func(opts *httpserver.Options) {
		opts.Conversations.Remote = plugins
		opts.PluginObjects.Plugins = plugins.Plugins
	})}

	first, err := a.Store.GetModel(t.Context(), a.modelID)
	if err != nil {
		t.Fatal(err)
	}
	safe := &model.LLMModel{ProviderID: first.ProviderID, Name: "sûr", Label: "sûr", ContextWindow: 8000, MaxOutputTokens: 1000, Enabled: true}
	if err := a.Store.SaveModel(t.Context(), safe); err != nil {
		t.Fatal(err)
	}
	a.safe = safe.ID

	a.open = a.collection("Notes")
	a.secret = a.collection("Appels d'offres", a.safe)
	a.allowModels(a.modelID, a.safe)

	return a
}

func (a *modelApp) collection(name string, models ...string) *model.PluginObject {
	a.T.Helper()

	object := &model.PluginObject{PluginID: "library", Type: "collection", Name: name, Values: `{"description":"x"}`, Enabled: true, Models: models}
	a.save(object)

	return object
}

func (a *modelApp) save(object *model.PluginObject) {
	a.T.Helper()

	if err := a.Store.SavePluginObject(a.T.Context(), object); err != nil {
		a.T.Fatal(err)
	}
}

func (a *modelApp) allowModels(models ...string) {
	a.PublishPolicy("analyst", model.PolicyDocument{
		Storages: model.ListRule{Allow: []string{a.storage.ID}}, Models: model.ListRule{Allow: models}, Tools: model.ListRule{Allow: allTools},
		ServerToolsAgent: model.ListRule{Allow: []string{"library.search"}}, ServerToolsShell: model.ListRule{Allow: []string{"library.search"}},
		Objects: map[string]*model.ListRule{"library/collection": {Allow: []string{model.Wildcard}}},
	})
}

func (a *modelApp) objects() objectsOut {
	a.T.Helper()

	var out objectsOut
	if status := a.client.JSON(http.MethodGet, "/api/workspaces/"+a.ws+"/objects", nil, &out); status != http.StatusOK {
		a.T.Fatalf("objects answered %d", status)
	}

	return out
}

func (a *modelApp) choose(object string, used bool) (int, objectsOut, testkit.APIError) {
	a.T.Helper()

	status, raw := a.client.Raw(http.MethodPut, "/api/workspaces/"+a.ws+"/objects/"+object, map[string]bool{"used": used})

	var (
		out    objectsOut
		failed testkit.APIError
	)
	_ = json.Unmarshal(raw, &out)
	_ = json.Unmarshal(raw, &failed)

	return status, out, failed
}

func (a *modelApp) pick(modelID string) (int, string) {
	a.T.Helper()

	status, raw := a.client.Raw(http.MethodPatch, "/api/workspaces/"+a.ws, map[string]string{"model_id": modelID})

	return status, string(raw)
}

// search has the agent search, and end its turn.
func (a *modelApp) search(id string) string {
	a.T.Helper()

	turn := a.ask("library_search", id)
	if status, out := a.invoke(turn, id, false); status != http.StatusOK || out.Message.ToolStatus != "ok" {
		a.T.Fatalf("invoke: %d %+v", status, out.Message)
	}
	last, _ := a.plugins.last("library.search")
	a.llm.Script(testkit.Reply{Content: "Bien."})
	a.step(turn)

	var names []string
	for _, object := range last.Objects {
		names = append(names, object.Name)
	}

	return strings.Join(names, ",")
}

func TestObjectModels_Choice(t *testing.T) {
	a := newModelApp(t)
	both := a.objects().models()

	// Off until the user turns it on: a restricted object must not take the
	// models of the workspaces that never needed it.
	if out := a.objects(); out.used(a.secret.ID) || !out.used(a.open.ID) || !strings.Contains(both, a.modelID) || !strings.Contains(both, a.safe) {
		t.Fatalf("at first: %+v", out)
	}
	if got := a.search("c1"); got != "Notes" {
		t.Errorf("the agent got %q", got)
	}

	// The only model left is selected, and the others are gone.
	status, out, _ := a.choose(a.secret.ID, true)
	if status != http.StatusOK || out.Workspace.ModelID != a.safe || out.models() != a.safe || !out.used(a.secret.ID) {
		t.Fatalf("turned on: %d %+v", status, out)
	}
	if status, body := a.pick(a.modelID); status != http.StatusForbidden || !strings.Contains(body, "Appels d'offres") {
		t.Errorf("the barred model: %d %s", status, body)
	}
	if status, body := a.client.Raw(http.MethodPatch, "/api/workspaces/"+a.ws, map[string]string{"model_id": a.modelID, "name": "Autre"}); status != http.StatusForbidden {
		t.Errorf("the barred model with a name: %d %s", status, body)
	}

	// Never read, it lets the models go once turned off.
	if _, out, _ := a.choose(a.secret.ID, false); out.models() != both || len(out.Objects.Held) != 0 {
		t.Errorf("turned off unread: %+v", out)
	}
	if status, body := a.pick(a.modelID); status != http.StatusOK {
		t.Fatalf("pick: %d %s", status, body)
	}

	// With several models left, the user picks.
	other := &model.LLMModel{Name: "autre", Label: "autre", ContextWindow: 8000, MaxOutputTokens: 1000, Enabled: true}
	if m, err := a.Store.GetModel(t.Context(), a.safe); err == nil {
		other.ProviderID = m.ProviderID
	}
	if err := a.Store.SaveModel(t.Context(), other); err != nil {
		t.Fatal(err)
	}
	a.allowModels(a.modelID, a.safe, other.ID)
	a.secret.Models = []string{a.safe, other.ID}
	a.save(a.secret)
	if _, out, _ := a.choose(a.secret.ID, true); out.Workspace.ModelID != "" || len(out.Models) != 2 {
		t.Errorf("several left: %+v", out)
	}

	// Two restricted objects leave what both allow.
	third := a.collection("Contrats", other.ID)
	if _, out, _ := a.choose(third.ID, true); out.Workspace.ModelID != other.ID || out.models() != other.ID {
		t.Errorf("two objects: %+v", out)
	}

	// No model left: nothing changes.
	fourth := a.collection("Paie", a.modelID)
	if status, _, failed := a.choose(fourth.ID, true); status != http.StatusUnprocessableEntity || failed.Error.Code != "no_model_for_objects" {
		t.Errorf("none left: %d %+v", status, failed)
	}
	if out := a.objects(); out.used(fourth.ID) || out.Workspace.ModelID != other.ID {
		t.Errorf("a refusal changed the workspace: %+v", out)
	}
}

// What the agent read stays in the conversation: turning the object off, or
// deleting it, does not hand it to another model. A reset does.
func TestObjectModels_HeldByTheConversation(t *testing.T) {
	a := newModelApp(t)
	both := a.objects().models()

	a.choose(a.secret.ID, true)
	if got := a.search("c1"); !strings.Contains(got, "Appels d'offres") {
		t.Fatalf("the agent got %q", got)
	}

	held := func(when string) {
		t.Helper()

		if out := a.objects(); out.models() != a.safe || len(out.Objects.Held) != 1 || out.Objects.Held[0] != "Appels d'offres" {
			t.Errorf("%s: %+v", when, out)
		}
		if status, _ := a.pick(a.modelID); status != http.StatusForbidden {
			t.Errorf("%s: the barred model answered %d", when, status)
		}
	}

	a.choose(a.secret.ID, false)
	held("turned off")

	// A summary comes from what was read.
	a.llm.Script(testkit.Reply{Content: "Résumé."})
	if status, body := a.client.Raw(http.MethodPost, "/api/workspaces/"+a.ws+"/compact", map[string]any{}); status != http.StatusOK {
		t.Fatalf("compact: %d %s", status, body)
	}
	held("summarized")

	a.save(&model.PluginObject{ID: a.secret.ID, PluginID: "library", Type: "collection", Name: "Appels d'offres", Values: `{"description":"x"}`, Models: []string{a.safe}})
	held("disabled")

	if err := a.Store.DeletePluginObject(t.Context(), a.secret.ID); err != nil {
		t.Fatal(err)
	}
	held("deleted")

	// The model selected by another way is refused before anything is sent.
	workspace, err := a.Store.GetWorkspace(t.Context(), a.ws)
	if err != nil {
		t.Fatal(err)
	}
	workspace.ModelID = a.modelID
	if err := a.Store.UpdateWorkspace(t.Context(), workspace); err != nil {
		t.Fatal(err)
	}
	calls := len(a.llm.Calls())
	if status, _ := a.client.Raw(http.MethodPost, "/api/workspaces/"+a.ws+"/turns", map[string]string{"content": "Suite", "holder": "tab"}); status != http.StatusForbidden {
		t.Errorf("a turn with the barred model: %d", status)
	}
	a.client.Raw(http.MethodPost, "/api/workspaces/"+a.ws+"/compact", map[string]any{})
	if len(a.llm.Calls()) != calls {
		t.Error("the provider was called")
	}

	if status, body := a.client.Raw(http.MethodPost, "/api/workspaces/"+a.ws+"/reset", map[string]any{}); status != http.StatusOK {
		t.Fatalf("reset: %d %s", status, body)
	}
	if out := a.objects(); out.models() != both || len(out.Objects.Held) != 0 {
		t.Errorf("after a reset: %+v", out)
	}

	// The first message edited takes the reset away: what was read may be seen
	// again, and counts again.
	var first int
	for _, message := range a.session("tab").Messages {
		if message.Role == "user" {
			first = message.Seq
			break
		}
	}
	a.pick(a.safe)
	if status, body := a.client.Raw(http.MethodPost, "/api/workspaces/"+a.ws+"/turns", map[string]any{"content": "Encore", "holder": "tab", "rewind": first}); status != http.StatusCreated {
		t.Fatalf("rewind: %d %s", status, body)
	}
	held("rewound")
}

// The rule of an object deleted after it was restricted is the last one it had,
// not the one of the day it was read.
func TestObjectModels_RestrictedThenDeleted(t *testing.T) {
	a := newModelApp(t)
	a.search("c1")

	a.open.Models = []string{a.safe}
	a.save(a.open)
	if err := a.Store.DeletePluginObject(t.Context(), a.open.ID); err != nil {
		t.Fatal(err)
	}

	if out := a.objects(); out.models() != a.safe || len(out.Objects.Held) != 1 {
		t.Errorf("after the deletion: %+v", out)
	}
}

// A choice made under a rule does not come back with it.
func TestObjectModels_ChoicesFollowTheRule(t *testing.T) {
	a := newModelApp(t)
	restrict := func(models ...string) {
		a.secret.Models = models
		a.save(a.secret)
	}

	a.choose(a.secret.ID, true)
	restrict()
	a.choose(a.secret.ID, false)
	restrict(a.safe)
	if out := a.objects(); out.used(a.secret.ID) {
		t.Error("the object the user turned off is on again")
	}

	a.choose(a.secret.ID, true)
	restrict()
	if out := a.objects(); !out.used(a.secret.ID) {
		t.Error("the object the user turned on is off")
	}
}

// A choice computed from what the workspace was a moment ago is not written.
func TestObjectModels_ChoiceRaces(t *testing.T) {
	a := newModelApp(t)

	before, err := a.Store.GetWorkspace(t.Context(), a.ws)
	if err != nil {
		t.Fatal(err)
	}
	after := *before
	after.ExcludedObjects = []string{a.open.ID}

	a.pick(a.safe)
	if err := a.Store.ChooseWorkspaceObjects(t.Context(), before, &after); !errors.Is(err, port.ErrConflict) {
		t.Errorf("over another model: %v", err)
	}

	a.pick(before.ModelID)
	a.start("Bonjour")
	if err := a.Store.ChooseWorkspaceObjects(t.Context(), before, &after); !errors.Is(err, port.ErrConflict) {
		t.Errorf("over an open turn: %v", err)
	}
}

// A rule set in the middle of a turn stops it before the next model call.
func TestObjectModels_RuleChangesDuringATurn(t *testing.T) {
	a := newModelApp(t)

	turn := a.ask("library_search", "c1")
	if status, _, failed := a.choose(a.secret.ID, true); status != http.StatusConflict {
		t.Errorf("a choice during a turn: %d %+v", status, failed)
	}
	if _, out := a.invoke(turn, "c1", false); out.Message.ToolStatus != "ok" {
		t.Fatalf("invoke: %+v", out.Message)
	}

	a.open.Models = []string{a.safe}
	a.save(a.open)

	calls := len(a.llm.Calls())
	a.llm.Script(testkit.Reply{Content: "Trop tard."})
	if out := a.step(turn); out.Status != http.StatusForbidden || len(a.llm.Calls()) != calls {
		t.Errorf("the step went on: %d %s", out.Status, out.Raw)
	}
	if session := a.session("tab"); session.Turn == nil || session.Turn.Status != "failed" || !strings.Contains(session.Turn.Error, "Notes") {
		t.Errorf("turn = %+v", session.Turn)
	}
}

// A command of a plugin puts what it found in a message.
func TestObjectModels_Command(t *testing.T) {
	a := newModelApp(t)
	a.choose(a.secret.ID, true)

	if status, body := a.client.Raw(http.MethodPost, "/api/workspaces/"+a.ws+"/turns", map[string]any{"content": "/chercher toiture", "holder": "tab", "command": true}); status != http.StatusCreated {
		t.Fatalf("command: %d %s", status, body)
	}
	if uses, err := a.Store.ListObjectUses(t.Context(), a.ws); err != nil || len(uses) != 2 {
		t.Errorf("uses = %+v, %v", uses, err)
	}
}

// The tool of a command runs before its turn opens: what another tab does
// meanwhile does not free what it found.
func TestObjectModels_CommandRaces(t *testing.T) {
	for name, meanwhile := range map[string]func(*modelApp){
		"reset": func(a *modelApp) {
			if status, body := a.client.Raw(http.MethodPost, "/api/workspaces/"+a.ws+"/reset", map[string]any{}); status != http.StatusOK {
				a.T.Errorf("reset: %d %s", status, body)
			}
		},
		"restricted then deleted": func(a *modelApp) {
			a.open.Models = []string{a.safe}
			a.save(a.open)
			if err := a.Store.DeletePluginObject(a.T.Context(), a.open.ID); err != nil {
				a.T.Error(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := newModelApp(t)
			a.plugins.behave = func(context.Context, string, json.RawMessage) (*service.RemoteResult, error) {
				meanwhile(a)

				return &service.RemoteResult{Content: "extrait confidentiel"}, nil
			}

			if status, body := a.client.Raw(http.MethodPost, "/api/workspaces/"+a.ws+"/turns", map[string]any{"content": "/chercher toiture", "holder": "tab", "command": true}); status != http.StatusCreated {
				t.Fatalf("command: %d %s", status, body)
			}
			uses, err := a.Store.ListObjectUses(t.Context(), a.ws)
			if err != nil || len(uses) != 1 {
				t.Fatalf("uses = %+v, %v", uses, err)
			}
			if name != "reset" && strings.Join(uses[0].Models, ",") != a.safe {
				t.Errorf("the last rule is lost: %+v", uses[0])
			}
		})
	}
}

// Lifting a restriction is a decision of the administrator: it counts for the
// conversations that hold excerpts too.
func TestObjectModels_RestrictionLifted(t *testing.T) {
	a := newModelApp(t)
	both := a.objects().models()

	a.choose(a.secret.ID, true)
	a.search("c1")
	a.secret.Models = nil
	a.save(a.secret)

	if out := a.objects(); out.models() != both || len(out.Objects.Held) != 0 {
		t.Errorf("once lifted: %+v", out)
	}
}

func TestObjectModels_Form(t *testing.T) {
	a := newModelApp(t)
	admin := a.Login(testkit.Verified(testkit.AdminEmail))
	edit := "/admin/objects/library/collection/edit"

	send := func(values url.Values) (int, string) {
		values.Set("action", "save")
		values.Set("name", "Notes")
		values.Set("enabled", "true")
		values.Set("id", a.open.ID)

		values.Set("_csrf", admin.CSRF)
		response := admin.Do(http.MethodPost, edit, "application/x-www-form-urlencoded", strings.NewReader(values.Encode()))
		defer response.Body.Close()
		page, _ := io.ReadAll(response.Body)

		return response.StatusCode, string(page)
	}
	models := func() string {
		object, err := a.Store.GetPluginObject(t.Context(), a.open.ID)
		if err != nil {
			t.Fatal(err)
		}

		return strings.Join(object.Models, ",")
	}

	// A list left empty would open the object to every model.
	if status, page := send(url.Values{"restricted": {"true"}}); status != http.StatusUnprocessableEntity || !strings.Contains(page, "Ajoutez un modèle au moins") || models() != "" {
		t.Errorf("restricted to none: %d", status)
	}
	if status, page := send(url.Values{"restricted": {"true"}, "models_allow_add": {"inconnu"}}); status != http.StatusUnprocessableEntity || !strings.Contains(page, "« inconnu »") || models() != "" {
		t.Errorf("an unknown model: %d", status)
	}
	// A model typed without the box is not dropped in silence.
	send(url.Values{"models_allow_add": {a.safe}})
	if got := models(); got != a.safe {
		t.Errorf("models = %q", got)
	}
	if _, page := admin.Raw(http.MethodGet, "/admin/objects/library/collection", nil); !strings.Contains(string(page), "Réservé à sûr") {
		t.Error("the list does not say whom the object is kept to")
	}
	// The form offers a readable name, and saves the identifier.
	send(url.Values{"models_allow_known": {a.safe}})
	if _, page := admin.Raw(http.MethodGet, edit+"?id="+a.open.ID, nil); !strings.Contains(string(page), `<option value="fake/sûr">`) {
		t.Error("the form does not offer the readable name of the model")
	}
	if status, _ := send(url.Values{"restricted": {"true"}, "models_allow_add": {"fake/sûr"}}); models() != a.safe {
		t.Errorf("the readable name: %d, models = %q", status, models())
	}
	if status, page := send(url.Values{"restricted": {"true"}, "models_allow_add": {"fake/inconnu"}}); status != http.StatusUnprocessableEntity || !strings.Contains(page, "« fake/inconnu »") {
		t.Errorf("an unknown readable name: %d", status)
	}
	send(url.Values{"models_allow_known": {a.safe}})
	if got := models(); got != "" {
		t.Errorf("the box unticked left %q", got)
	}
}
