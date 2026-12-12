package http_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/service"
	httpserver "github.com/bornholm/lightness/internal/http"
	"github.com/bornholm/lightness/internal/testkit"
)

// fakePlugins stands for the supervisor of the server plugins. It counts
// what reaches the plugins.
type fakePlugins struct {
	mu      sync.Mutex
	calls   map[string]int
	started chan string
	// behave decides what a call does.
	behave func(ctx context.Context, tool string, arguments json.RawMessage) (*service.RemoteResult, error)
}

func (f *fakePlugins) Tools() []service.RemoteTool {
	return []service.RemoteTool{
		{Name: "documents.render_pdf", Plugin: "render-pdf", Description: "Render Markdown as a PDF.", Input: map[string]any{"type": "object"}, Effects: nil},
		{Name: "crm.push", Plugin: "crm", Description: "Send a record to the CRM.", Input: map[string]any{"type": "object"}, Effects: []string{service.EffectTransmit}, Destinations: []string{"crm.exemple.fr"}},
		{Name: "mail.send", Plugin: "mail", Description: "Send a mail.", Input: map[string]any{"type": "object"}, Effects: []string{service.EffectTransmit}},
	}
}

func (f *fakePlugins) Plugins() []service.PluginStatus {
	tools := f.Tools()

	return []service.PluginStatus{
		{ID: "render-pdf", Version: "1.0.0", SHA256: strings.Repeat("ab", 32), State: service.PluginReady, Tools: tools[:1]},
		{ID: "crm", Version: "0.3.0", SHA256: strings.Repeat("cd", 32), State: service.PluginReady, Insecure: true, Destinations: []string{"crm.exemple.fr"}, Tools: tools[1:2]},
		{ID: "old", Version: "0.1.0", SHA256: strings.Repeat("ef", 32), State: service.PluginRefused, Reason: "contract version 0 is not supported"},
	}
}

func (f *fakePlugins) Invoke(ctx context.Context, tool string, arguments json.RawMessage, _ string) (*service.RemoteResult, error) {
	f.mu.Lock()
	f.calls[tool]++
	f.mu.Unlock()

	if f.started != nil {
		f.started <- tool
	}

	return f.behave(ctx, tool, arguments)
}

func (f *fakePlugins) count(tool string) int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.calls[tool]
}

func newRemoteApp(t *testing.T) (*agentApp, *fakePlugins) {
	t.Helper()

	plugins := &fakePlugins{calls: map[string]int{}, behave: func(context.Context, string, json.RawMessage) (*service.RemoteResult, error) {
		return &service.RemoteResult{Content: "ok"}, nil
	}}

	a := newAgentApp(t, 8000, func(opts *httpserver.Options) { opts.Conversations.Remote = plugins })

	return a, plugins
}

func (a *agentApp) allowRemote(tools ...string) {
	a.PublishPolicy("analyst", model.PolicyDocument{
		Storages: model.ListRule{Allow: []string{a.storage.ID}}, Models: model.ListRule{Allow: []string{a.modelID}},
		Tools: model.ListRule{Allow: allTools}, ServerToolsAgent: model.ListRule{Allow: tools},
	})
}

type invokeOut struct {
	Message  msgJSON `json:"message"`
	Replayed bool    `json:"replayed"`
	Files    []struct {
		Name string `json:"name"`
		Data []byte `json:"data"`
	} `json:"files"`
	Error testkit.APIError `json:"-"`
}

func (a *agentApp) invoke(turn, call string, confirmed bool) (int, invokeOut) {
	a.T.Helper()

	status, raw := a.client.Raw(http.MethodPost, "/api/workspaces/"+a.ws+"/turns/"+turn+"/tool-calls/"+call+"/invoke", map[string]bool{"confirmed": confirmed})

	var out invokeOut
	_ = json.Unmarshal(raw, &out)
	_ = json.Unmarshal(raw, &out.Error)

	return status, out
}

func (a *agentApp) ask(tool, call string) string {
	a.T.Helper()

	a.llm.Script(testkit.Reply{ToolCalls: []testkit.ReplyToolCall{{ID: call, Name: tool, Arguments: `{"markdown":"# Rapport"}`}}})

	turn := a.start("Fais-le")
	if stepped := a.step(turn); len(stepped.Messages) == 0 {
		a.T.Fatalf("the step failed: %.300s", stepped.Raw)
	}

	return turn
}

// AC-09: a server tool the model already knows is refused once its
// authorization is withdrawn, before the plugin is reached.
func TestAC09_RevokedServerTool(t *testing.T) {
	a, plugins := newRemoteApp(t)
	a.allowRemote("documents.render_pdf")

	session := a.session4("tab")

	offered := false
	for _, tool := range session.Tools {
		offered = offered || (tool.Spec.Name == "documents_render_pdf" && tool.Side == "server")
	}

	if !offered {
		t.Fatalf("the allowed server tool is not in the catalog")
	}

	turn := a.ask("documents_render_pdf", "c1")

	// The administrator withdraws the tool while the call is pending.
	a.allowRemote()

	status, out := a.invoke(turn, "c1", false)
	if status != http.StatusOK || out.Message.ToolStatus != "refused" {
		t.Fatalf("the revoked call answered %d %+v", status, out.Message)
	}

	if plugins.count("documents.render_pdf") != 0 {
		t.Fatalf("the plugin was reached after the revocation")
	}

	// Being offered to the agent is not being reachable by name: a tool
	// the policy never allowed is unknown to the turn.
	a.llm.Script(testkit.Reply{Content: "Je ne peux pas."})
	a.step(turn)

	a.allowRemote("documents.render_pdf")

	hidden := a.ask("crm_push", "c2")
	if status, out := a.invoke(hidden, "c2", true); status == http.StatusOK && out.Message.ToolStatus != "refused" {
		t.Fatalf("a tool that was never allowed ran: %d %+v", status, out.Message)
	}

	if plugins.count("crm.push") != 0 {
		t.Fatalf("a tool that was never allowed reached its plugin")
	}

	// The trace says who was refused what, and holds no content.
	entries, err := a.Store.ListAudit(t.Context(), 50)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	refused := false
	for _, entry := range entries {
		refused = refused || (entry.Action == "tool.invoke" && entry.Decision == "refused" && entry.Target == "documents_render_pdf")

		if strings.Contains(entry.Target, "Rapport") {
			t.Errorf("the audit holds content: %+v", entry)
		}
	}

	if !refused {
		t.Errorf("the refusal is not in the audit: %+v", entries)
	}
}

// AC-10, server side: a file a plugin produces goes back to the tab, and a
// plugin that crashes leaves the chat usable.
func TestAC10_ProducedFileAndCrash(t *testing.T) {
	a, plugins := newRemoteApp(t)
	a.allowRemote("documents.render_pdf")

	plugins.behave = func(_ context.Context, _ string, arguments json.RawMessage) (*service.RemoteResult, error) {
		if !strings.Contains(string(arguments), "Rapport") {
			t.Errorf("the plugin did not get the arguments: %s", arguments)
		}

		return &service.RemoteResult{Content: "1 page", Files: []service.ProducedFile{{Name: "rapport.pdf", MediaType: "application/pdf", Data: []byte("%PDF-1.7 ...")}}}, nil
	}

	turn := a.ask("documents_render_pdf", "c1")

	status, out := a.invoke(turn, "c1", false)
	if status != http.StatusOK || out.Message.ToolStatus != "ok" || len(out.Files) != 1 || !strings.HasPrefix(string(out.Files[0].Data), "%PDF-") {
		t.Fatalf("the render answered %d %+v", status, out)
	}

	if !strings.Contains(out.Message.Content, "rapport.pdf") || strings.Contains(out.Message.Content, "%PDF-") {
		t.Errorf("the recorded result should name the file and not hold it: %q", out.Message.Content)
	}

	// Nothing was published: the file is the tab's to write.
	if revision := lease(t, a.client, a.ws, "tab", true).Revision; revision != 1 {
		t.Errorf("the server published a file on its own: revision %d", revision)
	}

	// Asking again returns the recorded result, without the plugin.
	if _, again := a.invoke(turn, "c1", false); !again.Replayed || len(again.Files) != 0 || plugins.count("documents.render_pdf") != 1 {
		t.Errorf("the replay reached the plugin or returned files again")
	}

	a.llm.Script(testkit.Reply{Content: "Voilà."})
	a.step(turn)

	// The plugin crashes.
	plugins.behave = func(context.Context, string, json.RawMessage) (*service.RemoteResult, error) {
		return nil, &service.RemoteFailure{Kind: service.RemoteCrashed, IncidentID: "inc-42"}
	}

	crashed := a.ask("documents_render_pdf", "c2")

	status, out = a.invoke(crashed, "c2", false)
	if status != http.StatusOK || out.Message.ToolStatus != "error" || !strings.Contains(out.Message.Content, "inc-42") || len(out.Files) != 0 {
		t.Fatalf("the crash answered %d %+v", status, out)
	}

	a.llm.Script(testkit.Reply{Content: "L'outil est indisponible."})

	if done := a.step(crashed); done.Turn.Status != "done" {
		t.Fatalf("the chat is not usable after the crash: %.300s", done.Raw)
	}
}

// AC-11 and SRV-04: an action outside the instance needs an approved
// destination and the user's word. Stopped while it runs, it is never
// replayed, no late answer is recorded, and its state is said unknown.
func TestAC11_ExternalActionStopped(t *testing.T) {
	a, plugins := newRemoteApp(t)
	a.allowRemote("crm.push", "mail.send")

	// No approved destination: never run.
	blocked := a.ask("mail_send", "c0")
	if status, out := a.invoke(blocked, "c0", true); status != http.StatusOK || out.Message.ToolStatus != "refused" || plugins.count("mail.send") != 0 {
		t.Fatalf("a tool without approved destination answered %d %+v", status, out.Message)
	}

	a.llm.Script(testkit.Reply{Content: "Impossible."})
	a.step(blocked)

	// Without the user's word: not run. Declined: not run.
	declined := a.ask("crm_push", "c1")
	if status, out := a.invoke(declined, "c1", false); status != http.StatusConflict || out.Error.Error.Code != "confirmation_required" {
		t.Fatalf("an unconfirmed external action answered %d %+v", status, out.Error)
	}

	status, raw := a.client.Raw(http.MethodPost, "/api/workspaces/"+a.ws+"/turns/"+declined+"/tool-calls/c1/decline", nil)
	if status != http.StatusOK || !strings.Contains(string(raw), `"refused"`) || plugins.count("crm.push") != 0 {
		t.Fatalf("declining answered %d %.200s", status, raw)
	}

	a.llm.Script(testkit.Reply{Content: "Entendu."})
	a.step(declined)

	// Confirmed, then stopped while the plugin works.
	plugins.started = make(chan string, 1)
	release := make(chan struct{})

	plugins.behave = func(ctx context.Context, _ string, _ json.RawMessage) (*service.RemoteResult, error) {
		select {
		case <-ctx.Done():
			return nil, &service.RemoteFailure{Kind: service.RemoteCancelled}
		case <-release:
			return &service.RemoteResult{Content: "sent late"}, nil
		}
	}

	turn := a.ask("crm_push", "c2")

	type answer struct {
		status int
		out    invokeOut
	}

	done := make(chan answer, 1)

	go func() {
		status, out := a.invoke(turn, "c2", true)
		done <- answer{status, out}
	}()

	select {
	case <-plugins.started:
	case <-time.After(5 * time.Second):
		t.Fatalf("the plugin was never called")
	}

	if status, _ := a.client.Raw(http.MethodPost, "/api/workspaces/"+a.ws+"/turns/"+turn+"/stop", nil); status != http.StatusOK {
		t.Fatalf("stop answered %d", status)
	}

	// The plugin answers after the stop.
	close(release)

	late := <-done
	if late.status == http.StatusOK && late.out.Message.Content == "sent late" {
		t.Fatalf("the late answer was returned as the result")
	}

	session := a.session4("tab")

	var recorded []msgJSON
	for _, message := range session.Messages {
		if message.Role == "tool" && message.ToolCallID == "c2" {
			recorded = append(recorded, message)
		}
	}

	if len(recorded) != 1 || recorded[0].ToolStatus != "unknown" || strings.Contains(recorded[0].Content, "sent late") {
		t.Fatalf("expected one result saying the state is unknown, got %+v", recorded)
	}

	if session.Turn.Status != "interrupted" {
		t.Errorf("the turn should be interrupted: %+v", session.Turn)
	}

	// Asking again does not reach the plugin a second time.
	if _, again := a.invoke(turn, "c2", true); !again.Replayed || plugins.count("crm.push") != 1 {
		t.Errorf("the external action was replayed: %d calls", plugins.count("crm.push"))
	}

	// A call cut short without a stop (the tab is gone) is not run again
	// either: its state is unknown.
	plugins.started = nil
	plugins.behave = func(context.Context, string, json.RawMessage) (*service.RemoteResult, error) {
		return nil, &service.RemoteFailure{Kind: service.RemoteCrashed, IncidentID: "inc-7"}
	}

	cut := a.ask("crm_push", "c3")
	if status, out := a.invoke(cut, "c3", true); status != http.StatusOK || out.Message.ToolStatus != "unknown" {
		t.Fatalf("a crash during an external action answered %d %+v", status, out.Message)
	}
}

// SRV-02: the administration shows what the operator deployed. It offers no
// way to upload a binary or to name a command.
func TestAdmin_ServerToolsPage(t *testing.T) {
	a, _ := newRemoteApp(t)
	admin := a.Login(testkit.Verified(testkit.AdminEmail))

	status, raw := admin.Raw(http.MethodGet, "/admin/tools", nil)
	page := string(raw)

	if status != http.StatusOK {
		t.Fatalf("the page answered %d", status)
	}

	for _, expected := range []string{"documents.render_pdf", "crm.push", "crm.exemple.fr", "Sans isolation", "contract version 0 is not supported", "server_tools_agent"} {
		if !strings.Contains(page, expected) {
			t.Errorf("the page does not show %q", expected)
		}
	}

	if strings.Contains(page, `type="file"`) || strings.Contains(page, `action="/admin/tools`) {
		t.Errorf("the page offers a form: deploying a plugin is not done here")
	}

	if status, _ := a.client.Raw(http.MethodGet, "/admin/tools", nil); status != http.StatusNotFound {
		t.Errorf("the page answered %d to an analyst", status)
	}
}
