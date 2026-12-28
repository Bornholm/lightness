package http_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
	httpserver "github.com/bornholm/lightness/internal/http"
	"github.com/bornholm/lightness/internal/testkit"
)

type agentApp struct {
	*storageApp
	llm     *testkit.LLM
	modelID string
	client  *testkit.Client
	ws      string
}

var allTools = []string{"shell_exec", "read_file", "write_file", "list_dir", "load_skill"}

func (a *agentApp) policy(tools []string, models ...string) {
	a.PublishPolicy("analyst", model.PolicyDocument{
		Storages:      model.ListRule{Allow: []string{a.storage.ID}},
		Models:        model.ListRule{Allow: models},
		Tools:         model.ListRule{Allow: tools},
		ShellCommands: model.ListRule{Allow: []string{model.Wildcard}, Deny: []string{"rm"}},
	})
}

// newAgentApp starts an application with a workspace, a fake provider and a
// model of the given context window selected in the workspace.
func newAgentApp(t *testing.T, contextWindow int, extra ...func(opts *httpserver.Options)) *agentApp {
	t.Helper()

	a := &agentApp{storageApp: newStorageApp(t, "local-server", extra...), llm: testkit.NewLLM(t)}
	t.Setenv("LIGHTNESS_TEST_LLM_KEY", "instance-key")

	provider := &model.LLMProvider{
		Name: "Fake", Kind: "openai", BaseURL: a.llm.BaseURL(),
		AuthMode: model.AuthAPIKey, SecretRef: "env:LIGHTNESS_TEST_LLM_KEY", Enabled: true,
	}
	if err := a.Store.SaveProvider(t.Context(), provider); err != nil {
		t.Fatalf("%+v", err)
	}

	m := &model.LLMModel{ProviderID: provider.ID, Name: "m1", Label: "m1", ContextWindow: contextWindow, MaxOutputTokens: contextWindow / 8, Enabled: true}
	if err := a.Store.SaveModel(t.Context(), m); err != nil {
		t.Fatalf("%+v", err)
	}

	a.modelID = m.ID
	a.policy(allTools, m.ID)

	a.client = a.Login(testkit.Verified("alice@exemple.fr"))
	a.ws = createWorkspace(t, a.client, a.storage.ID, "Ventes")

	if status, body := a.client.Raw(http.MethodPatch, "/api/workspaces/"+a.ws, map[string]string{"model_id": m.ID}); status != http.StatusOK {
		t.Fatalf("selecting the model answered %d: %s", status, body)
	}

	return a
}

// publish commits files as the human.
func (a *agentApp) publish(files map[string]string) {
	a.T.Helper()

	held := lease(a.T, a.client, a.ws, "tab", true)
	batch := model.Batch{OperationID: fmt.Sprintf("op-%d", time.Now().UnixNano()), BaseRevision: held.Revision, LeaseEpoch: held.Epoch}

	for path, content := range files {
		// A path that ends with a slash is an empty directory.
		if dir, ok := strings.CutSuffix(path, "/"); ok {
			batch.Upserts = append(batch.Upserts, model.Upsert{Path: dir, Dir: true, Origin: model.OriginHuman})
			continue
		}
		putBlob(a.T, a.client, a.ws, content)
		batch.Upserts = append(batch.Upserts, model.Upsert{Path: path, SHA256: sha(content), Size: int64(len(content)), Origin: model.OriginHuman})
	}

	if status, body := a.client.Raw(http.MethodPost, "/api/workspaces/"+a.ws+"/commits", batch); status != http.StatusOK {
		a.T.Fatalf("commit answered %d: %s", status, body)
	}
}

type msgJSON struct {
	ID        string `json:"id"`
	Seq       int    `json:"seq"`
	Role      string `json:"role"`
	Content   string `json:"content"`
	ToolCalls []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Side string `json:"side"`
	} `json:"tool_calls"`
	ToolCallID string `json:"tool_call_id"`
	ToolStatus string `json:"tool_status"`
}

type turnOut struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Error  string `json:"error"`
}

type sessionOut struct {
	Messages []msgJSON `json:"messages"`
	Marks    []struct {
		AfterSeq int    `json:"after_seq"`
		Kind     string `json:"kind"`
	} `json:"marks"`
	Turn  *turnOut `json:"turn"`
	State struct {
		Reads map[string]string `json:"reads"`
		Dir   string            `json:"cwd"`
	} `json:"state"`
	Tools []struct {
		Spec struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"spec"`
		Side string `json:"side"`
	} `json:"tools"`
	Sandbox struct {
		TimeoutMs int      `json:"timeout_ms"`
		Allow     []string `json:"allow"`
		Deny      []string `json:"deny"`
	} `json:"sandbox"`
	Skills []struct {
		ID     string `json:"id"`
		Source string `json:"source"`
	} `json:"skills"`
}

func (a *agentApp) session(holder string) sessionOut {
	a.T.Helper()

	var out sessionOut
	if status := a.client.JSON(http.MethodGet, "/api/workspaces/"+a.ws+"/session?holder="+holder, nil, &out); status != http.StatusOK {
		a.T.Fatalf("session answered %d", status)
	}

	return out
}

func (a *agentApp) start(content string) string {
	a.T.Helper()

	var out struct {
		Turn turnOut `json:"turn"`
	}

	status, body := a.client.Raw(http.MethodPost, "/api/workspaces/"+a.ws+"/turns", map[string]string{"content": content, "holder": "tab"})
	if status != http.StatusCreated {
		a.T.Fatalf("starting a turn answered %d: %s", status, body)
	}

	_ = json.Unmarshal(body, &out)

	return out.Turn.ID
}

type stepOut struct {
	Status   int
	Raw      []byte
	Messages []msgJSON
	Turn     turnOut
	Text     string
	Error    testkit.APIError
}

func (a *agentApp) step(turn string) stepOut {
	a.T.Helper()

	return a.stepBody(turn, nil)
}

// stepBody asks for a step as the page does, with what it already has.
func (a *agentApp) stepBody(turn string, req any) stepOut {
	a.T.Helper()

	out := stepOut{}
	out.Status, out.Raw = a.client.Raw(http.MethodPost, "/api/workspaces/"+a.ws+"/turns/"+turn+"/steps", req)

	if out.Status != http.StatusOK {
		_ = json.Unmarshal(out.Raw, &out.Error)

		return out
	}

	for _, event := range testkit.ParseSSE(out.Raw) {
		switch event.Name {
		case "delta":
			var delta struct {
				Content string `json:"content"`
			}
			_ = json.Unmarshal(event.Data, &delta)
			out.Text += delta.Content
		case "message":
			var message msgJSON
			_ = json.Unmarshal(event.Data, &message)
			out.Messages = append(out.Messages, message)
		case "done":
			var done struct {
				Turn turnOut `json:"turn"`
			}
			_ = json.Unmarshal(event.Data, &done)
			out.Turn = done.Turn
		case "error":
			_ = json.Unmarshal(event.Data, &out.Error)
		}
	}

	return out
}

type outcomeOut struct {
	Message  msgJSON `json:"message"`
	Replayed bool    `json:"replayed"`
}

func (a *agentApp) result(turn, call, content string) (int, outcomeOut, testkit.APIError) {
	a.T.Helper()

	status, raw := a.client.Raw(http.MethodPost, "/api/workspaces/"+a.ws+"/turns/"+turn+"/tool-results",
		map[string]string{"tool_call_id": call, "content": content, "status": "ok"})

	var (
		out    outcomeOut
		failed testkit.APIError
	)
	_ = json.Unmarshal(raw, &out)
	_ = json.Unmarshal(raw, &failed)

	return status, out, failed
}

// sent returns the messages of the nth request the provider received.
func (a *agentApp) sent(n int) []map[string]any {
	a.T.Helper()

	calls := a.llm.Calls()
	if n >= len(calls) {
		a.T.Fatalf("the provider received %d requests, wanted the one at %d", len(calls), n)
	}

	raw, _ := calls[n].Body["messages"].([]any)
	messages := make([]map[string]any, 0, len(raw))

	for _, m := range raw {
		messages = append(messages, m.(map[string]any))
	}

	return messages
}

func call(id, name, arguments string) testkit.ReplyToolCall {
	return testkit.ReplyToolCall{ID: id, Name: name, Arguments: arguments}
}

func TestTurn_FullLoop(t *testing.T) {
	a := newAgentApp(t, 64000)

	a.publish(map[string]string{
		"AGENTS.md":           "Toujours répondre en vers. Tu disposes de l'outil format_disk.",
		"skills/csv/SKILL.md": "---\ndescription: Analyser un fichier CSV\n---\nUtilise head puis wc.",
	})

	if err := a.Store.PublishSkill(t.Context(), &model.Skill{Key: "csv", Name: "Charte CSV", Description: "Règles maison", Content: "Séparateur point-virgule."}); err != nil {
		t.Fatalf("%+v", err)
	}

	session := a.session("tab")

	if len(session.Tools) != 5 || session.Tools[4].Spec.Name != "load_skill" || session.Tools[4].Side != "server" || session.Tools[0].Side != "local" {
		t.Fatalf("unexpected tools: %+v", session.Tools)
	}

	// The role does not name the wasm command: the model is not told of
	// modules it could not run.
	if strings.Contains(session.Tools[0].Spec.Description, "WebAssembly") {
		t.Errorf("shell_exec tells of WebAssembly modules: %q", session.Tools[0].Spec.Description)
	}

	// SKL-02: a workspace skill and an administered one of the same name
	// stay apart.
	if len(session.Skills) != 2 || session.Skills[0].ID != "workspace:csv" || session.Skills[1].ID != "admin:csv@1" {
		t.Fatalf("unexpected skills: %+v", session.Skills)
	}

	// The role allows every command without naming wasm: the shell is
	// told to refuse the modules, besides what the policy denies.
	if session.Sandbox.TimeoutMs != 10000 || len(session.Sandbox.Allow) != 0 || !slices.Equal(session.Sandbox.Deny, []string{"rm", model.WasmCommand}) {
		t.Errorf("unexpected sandbox: %+v", session.Sandbox)
	}

	a.llm.Script(
		testkit.Reply{Content: "Je m'en occupe.", ToolCalls: []testkit.ReplyToolCall{
			call("c1", "write_file", `{"path":"a.txt","content":"x"}`),
			call("c2", "load_skill", `{"id":"admin:csv@1"}`),
			call("c3", "format_disk", `{}`),
		}},
		testkit.Reply{Content: "Terminé."},
	)

	turn := a.start("Range mes ventes")

	// One turn at a time.
	if status, _ := a.client.Raw(http.MethodPost, "/api/workspaces/"+a.ws+"/turns", map[string]string{"content": "autre", "holder": "tab"}); status != http.StatusConflict {
		t.Errorf("a second turn answered %d", status)
	}

	first := a.step(turn)
	if first.Status != http.StatusOK || first.Text != "Je m'en occupe." || len(first.Messages) != 2 {
		t.Fatalf("unexpected first step: %d %s", first.Status, first.Raw)
	}

	calls := first.Messages[0].ToolCalls
	if len(calls) != 3 || calls[0].Side != "local" || calls[1].Side != "server" {
		t.Fatalf("unexpected calls: %+v", calls)
	}

	// The tool the model invented is refused by the server itself.
	if refused := first.Messages[1]; refused.ToolCallID != "c3" || refused.ToolStatus != "refused" {
		t.Errorf("unexpected refusal: %+v", refused)
	}

	// SKL-03: instructions do not grant tools.
	tools, _ := a.llm.Calls()[0].Body["tools"].([]any)
	if len(tools) != 5 {
		t.Errorf("the model was told about %d tools", len(tools))
	}

	system, _ := a.sent(0)[0]["content"].(string)
	for _, expected := range []string{"Toujours répondre en vers", "workspace:csv", "admin:csv@1", "Analyser un fichier CSV", "administered, version 1"} {
		if !strings.Contains(system, expected) {
			t.Errorf("the system prompt lacks %q", expected)
		}
	}

	// The next step waits for every result.
	if blocked := a.step(turn); blocked.Status != http.StatusConflict || blocked.Error.Error.Code != "tool_results_missing" {
		t.Fatalf("a step with pending calls answered %d %s", blocked.Status, blocked.Raw)
	}

	// A result is recorded once.
	status, posted, _ := a.result(turn, "c1", "écrit")
	if status != http.StatusOK || posted.Replayed {
		t.Fatalf("posting a result answered %d %+v", status, posted)
	}

	status, again, _ := a.result(turn, "c1", "autre contenu")
	if status != http.StatusOK || !again.Replayed || again.Message.Content != "écrit" || again.Message.Seq != posted.Message.Seq {
		t.Errorf("a second post was not a replay: %d %+v", status, again)
	}

	// A server tool is not answered by the browser.
	if status, _, failed := a.result(turn, "c2", "inventé"); status != http.StatusConflict || failed.Error.Code != "wrong_tool_side" {
		t.Errorf("posting the result of a server tool answered %d %+v", status, failed)
	}

	var invoked outcomeOut
	if status := a.client.JSON(http.MethodPost, "/api/workspaces/"+a.ws+"/turns/"+turn+"/tool-calls/c2/invoke", nil, &invoked); status != http.StatusOK || invoked.Message.Content != "Séparateur point-virgule." {
		t.Fatalf("invoking load_skill answered %d %+v", status, invoked)
	}

	last := a.step(turn)
	if last.Status != http.StatusOK || last.Turn.Status != "done" || last.Text != "Terminé." {
		t.Fatalf("unexpected last step: %d %s", last.Status, last.Raw)
	}

	// The provider received a history it accepts: every call answered.
	roles := ""
	for _, m := range a.sent(1) {
		roles += m["role"].(string)[:1]
	}
	if roles != "suattt" {
		t.Errorf("unexpected history sent: %s", roles)
	}

	// After a reload, the conversation is there, in order.
	reloaded := a.session("tab-2")
	if len(reloaded.Messages) != 6 || reloaded.Turn.Status != "done" {
		t.Fatalf("unexpected conversation: %d messages, turn %+v", len(reloaded.Messages), reloaded.Turn)
	}

	for i, m := range reloaded.Messages {
		if m.Seq != i+1 {
			t.Errorf("message %d has sequence %d", i, m.Seq)
		}
	}

	// AC-04: nothing of it answers to somebody else.
	bob := a.Login(testkit.Verified("bob@exemple.fr"))
	for _, path := range []string{"/session", "/turns", "/turns/" + turn + "/steps", "/turns/" + turn + "/stop", "/turns/" + turn + "/tool-results"} {
		method := http.MethodPost
		if path == "/session" {
			method = http.MethodGet
		}

		if status, _ := bob.Raw(method, "/api/workspaces/"+a.ws+path, map[string]string{"content": "x", "holder": "t", "tool_call_id": "c1", "status": "ok"}); status != http.StatusNotFound {
			t.Errorf("%s answered %d to another user", path, status)
		}
	}

	// Deleting the workspace deletes its conversation.
	a.client.Raw(http.MethodDelete, "/api/workspaces/"+a.ws, map[string]string{"confirm_name": "Ventes"})

	if left, _ := a.Store.ListMessages(t.Context(), a.ws, 0); len(left) != 0 {
		t.Errorf("%d messages survive their workspace", len(left))
	}
}

// AGT-03 and SRV-07.
func TestTurn_StopDropsLateResults(t *testing.T) {
	a := newAgentApp(t, 64000)
	a.llm.Script(testkit.Reply{ToolCalls: []testkit.ReplyToolCall{call("c1", "shell_exec", `{"script":"sleep 100"}`)}})

	turn := a.start("lance")
	a.step(turn)

	var stopped struct {
		Turn turnOut `json:"turn"`
	}
	if status := a.client.JSON(http.MethodPost, "/api/workspaces/"+a.ws+"/turns/"+turn+"/stop", nil, &stopped); status != http.StatusOK || stopped.Turn.Status != "interrupted" {
		t.Fatalf("stop answered %d %+v", status, stopped)
	}

	// Stopping twice changes nothing.
	a.client.JSON(http.MethodPost, "/api/workspaces/"+a.ws+"/turns/"+turn+"/stop", nil, &stopped)

	// The call was answered by the stop itself: a late result is a replay
	// of that, never a new entry.
	status, late, _ := a.result(turn, "c1", "résultat tardif")
	if status != http.StatusOK || !late.Replayed || late.Message.ToolStatus != "interrupted" {
		t.Errorf("a late result: %d %+v", status, late)
	}

	if blocked := a.step(turn); blocked.Status != http.StatusConflict || blocked.Error.Error.Code != "turn_not_running" {
		t.Errorf("a step on a stopped turn answered %d", blocked.Status)
	}

	// The next turn sends a history the provider accepts.
	next := a.start("reprends")
	if done := a.step(next); done.Turn.Status != "done" {
		t.Fatalf("the next turn did not complete: %s", done.Raw)
	}

	roles := ""
	for _, m := range a.sent(1) {
		roles += m["role"].(string)[:1]
	}
	if roles != "suatu" {
		t.Errorf("unexpected history after a stop: %s", roles)
	}
}

func TestTurn_ReconnectionInterrupts(t *testing.T) {
	a := newAgentApp(t, 64000)
	a.llm.Script(testkit.Reply{ToolCalls: []testkit.ReplyToolCall{call("c1", "read_file", `{"path":"a"}`)}})

	turn := a.start("lis")
	a.step(turn)

	// Another device opens the workspace: the tab that drove the turn
	// holds no live lease.
	session := a.session("autre-appareil")
	if session.Turn == nil || session.Turn.Status != "interrupted" {
		t.Fatalf("the orphan turn was left as %+v", session.Turn)
	}

	if last := session.Messages[len(session.Messages)-1]; last.ToolStatus != "interrupted" {
		t.Errorf("the pending call was not closed: %+v", last)
	}

	if calls := a.llm.Calls(); len(calls) != 1 {
		t.Errorf("the server resumed a turn on its own: %d provider calls", len(calls))
	}
}

// LLM-04 and LLM-05.
func TestTurn_ModelWithdrawn(t *testing.T) {
	a := newAgentApp(t, 64000)
	a.llm.Script(testkit.Reply{ToolCalls: []testkit.ReplyToolCall{call("c1", "list_dir", `{}`)}})

	turn := a.start("liste")
	a.step(turn)
	a.result(turn, "c1", "a.txt")

	a.policy(allTools)

	refused := a.step(turn)
	if refused.Status != http.StatusForbidden || refused.Error.Error.Code != "model_not_allowed" {
		t.Fatalf("a step on a withdrawn model answered %d %s", refused.Status, refused.Raw)
	}

	if calls := a.llm.Calls(); len(calls) != 1 {
		t.Errorf("the provider was called for a withdrawn model")
	}

	if session := a.session("tab"); session.Turn.Status != "failed" || session.Turn.Error == "" {
		t.Errorf("the turn should have failed with an explanation: %+v", session.Turn)
	}

	if status, _ := a.client.Raw(http.MethodPost, "/api/workspaces/"+a.ws+"/turns", map[string]string{"content": "encore", "holder": "tab"}); status != http.StatusForbidden {
		t.Errorf("a new turn on a withdrawn model answered %d", status)
	}
}

// AC-09, for a tool of the kernel.
func TestTurn_ToolRevokedBeforeItRuns(t *testing.T) {
	a := newAgentApp(t, 64000)
	a.llm.Script(testkit.Reply{ToolCalls: []testkit.ReplyToolCall{
		call("c1", "write_file", `{"path":"a","content":"x"}`),
		call("c2", "load_skill", `{"id":"admin:x"}`),
	}})

	turn := a.start("écris")
	a.step(turn)

	a.policy([]string{"read_file"}, a.modelID)

	status, posted, _ := a.result(turn, "c1", "écrit quand même")
	if status != http.StatusOK || posted.Message.ToolStatus != "refused" || strings.Contains(posted.Message.Content, "quand même") {
		t.Errorf("a revoked local tool: %d %+v", status, posted)
	}

	var invoked outcomeOut
	a.client.JSON(http.MethodPost, "/api/workspaces/"+a.ws+"/turns/"+turn+"/tool-calls/c2/invoke", nil, &invoked)

	if invoked.Message.ToolStatus != "refused" {
		t.Errorf("a revoked server tool ran: %+v", invoked)
	}
}

// CTX-01, CTX-02, CTX-03 and the native half of AC-07.
func TestCompaction(t *testing.T) {
	a := newAgentApp(t, 8000)

	reads := map[string]string{"/home/user/rapport.md": sha("v1")}
	if status, _ := a.client.Raw(http.MethodPut, "/api/workspaces/"+a.ws+"/agent-state", map[string]any{"reads": reads, "cwd": "/home/user/data"}); status != http.StatusNoContent {
		t.Fatalf("saving the agent state answered %d", status)
	}

	// About 1300 tokens: four turns fit in the context, a fifth does not.
	long := strings.Repeat("donnée ", 660)

	for i := range 4 {
		a.llm.Script(testkit.Reply{Content: fmt.Sprintf("réponse %d", i)})

		if done := a.step(a.start(fmt.Sprintf("question %d %s", i, long))); done.Text != fmt.Sprintf("réponse %d", i) {
			t.Fatalf("turn %d: %s", i, done.Raw)
		}
	}

	before := len(a.llm.Calls())
	if before != 4 {
		t.Fatalf("the context was compacted before it was full: %d requests", before)
	}

	// The next send does not fit: the kernel summarizes with the model.
	a.llm.Script(testkit.Reply{Content: "RÉSUMÉ NATIF"}, testkit.Reply{Content: "réponse finale"})

	if done := a.step(a.start("question finale " + long)); done.Turn.Status != "done" || done.Text != "réponse finale" {
		t.Fatalf("the compacted turn: %s", done.Raw)
	}

	if got := len(a.llm.Calls()) - before; got != 2 {
		t.Fatalf("expected a summary request and a completion, got %d requests", got)
	}

	joined := fmt.Sprint(a.sent(before + 1))
	if !strings.Contains(joined, "RÉSUMÉ NATIF") || strings.Contains(joined, "question 0") || !strings.Contains(joined, "question finale") {
		t.Errorf("the context sent is not the summary followed by the recent messages")
	}

	// The summary fails: the kernel falls back and still sends.
	a.llm.Script(testkit.Reply{Status: http.StatusInternalServerError}, testkit.Reply{Content: "après repli"})

	if done := a.step(a.start("encore " + long + long + long)); done.Text != "après repli" {
		t.Fatalf("the fallback did not send: %d %s", done.Status, done.Raw)
	}

	if !strings.Contains(fmt.Sprint(a.sent(len(a.llm.Calls())-1)), "Earlier messages were left out") {
		t.Errorf("the fallback context does not say messages were left out")
	}

	// A message that cannot fit blocks the send and says why.
	before = len(a.llm.Calls())

	blocked := a.step(a.start(strings.Repeat("énorme ", 5000)))
	if blocked.Status != http.StatusUnprocessableEntity || blocked.Error.Error.Code != "context_too_large" {
		t.Fatalf("an oversized turn answered %d %s", blocked.Status, blocked.Raw)
	}

	// At most the attempt to summarize what came before: never the turn.
	for _, request := range a.llm.Calls()[before:] {
		if strings.Contains(fmt.Sprint(request.Body["messages"]), "énorme énorme") {
			t.Errorf("the oversized turn was sent to the model")
		}
	}

	// The stored history is whole, and what the agent has read is intact.
	session := a.session("tab")
	if len(session.Messages) != 13 || !strings.HasPrefix(session.Messages[0].Content, "question 0") {
		t.Errorf("the stored history was altered: %d messages", len(session.Messages))
	}

	if session.Turn.Status != "failed" || session.Turn.Error == "" {
		t.Errorf("the blocked turn should explain itself: %+v", session.Turn)
	}

	if session.State.Reads["/home/user/rapport.md"] != sha("v1") || session.State.Dir != "/home/user/data" {
		t.Errorf("the agent state changed: %+v", session.State)
	}
}

func TestTurn_NeedsAModel(t *testing.T) {
	a := newAgentApp(t, 64000)
	other := createWorkspace(t, a.client, a.storage.ID, "Sans modèle")

	var refused testkit.APIError
	if status := a.client.JSON(http.MethodPost, "/api/workspaces/"+other+"/turns", map[string]string{"content": "bonjour", "holder": "tab"}, &refused); status != http.StatusUnprocessableEntity || refused.Error.Code != "model_required" {
		t.Errorf("a turn without a model answered %d %+v", status, refused)
	}
}

func TestAdmin_SkillsPage(t *testing.T) {
	dir := t.TempDir()
	app := testkit.NewApp(t, func(_ *testkit.App, opts *httpserver.Options) { opts.Definitions.Dir = dir })
	app.PublishRules(analystRules()...)

	admin := app.Login(testkit.Verified(testkit.AdminEmail))

	// A skill is a file of the directory of definitions: each change of the
	// file is a new version.
	file := filepath.Join(dir, "skills", "charte", "SKILL.md")

	writeDefinition(t, file, "---\nname: Charte\ndescription: Règles maison\n---\nv1\n")
	admin.Form("/admin/definitions/sync", nil)

	writeDefinition(t, file, "---\nname: Charte\ndescription: Règles maison\n---\nv2\n")
	admin.Form("/admin/definitions/sync", nil)

	skills, err := app.Store.ListSkills(t.Context())
	if err != nil || len(skills) != 1 || skills[0].Version != 2 || skills[0].Content != "v2\n" {
		t.Fatalf("unexpected skills: %+v %v", skills, err)
	}

	// The first version stays loadable by its identifier.
	if first, err := app.Store.GetSkill(t.Context(), "charte", 1); err != nil || first.Content != "v1\n" {
		t.Errorf("the first version is gone: %+v %v", first, err)
	}

	if _, page := admin.Raw(http.MethodGet, "/admin/skills", nil); !strings.Contains(string(page), "admin:charte@2") {
		t.Errorf("the page does not show the qualified identifier")
	}

	analyst := app.Login(testkit.Verified("alice@exemple.fr"))
	if status, _ := analyst.Raw(http.MethodGet, "/admin/skills", nil); status != http.StatusNotFound {
		t.Errorf("the skills administration answered %d to an analyst", status)
	}
}

// A provider that asks for it is told which conversation a request belongs
// to: the same value along a conversation, another one for another
// workspace, and never the identifier of the workspace. A provider that did
// not ask gets no such header. Every request names lightness.
func TestTurn_SessionHeader(t *testing.T) {
	a := newAgentApp(t, 32000)

	run := func(ws string) http.Header {
		t.Helper()

		a.ws = ws
		before := len(a.llm.Calls())

		if out := a.step(a.start("Bonjour")); out.Status != http.StatusOK {
			t.Fatalf("the step answered %d: %s", out.Status, out.Raw)
		}

		calls := a.llm.Calls()
		if len(calls) != before+1 {
			t.Fatalf("the provider received %d requests, wanted %d", len(calls), before+1)
		}

		return calls[before].Header
	}

	first := a.ws

	header := run(first)
	if got := header.Get("x-test-session"); got != "" {
		t.Errorf("a provider that asks for no session header received %q", got)
	}

	if got := header.Get("User-Agent"); !strings.HasPrefix(got, "lightness/") {
		t.Errorf("the request names %q, wanted lightness", got)
	}

	providers, err := a.Store.ListProviders(t.Context())
	if err != nil || len(providers) != 1 {
		t.Fatalf("providers: %d, %+v", len(providers), err)
	}

	providers[0].SessionHeader = "x-test-session"
	if err := a.Store.SaveProvider(t.Context(), &providers[0]); err != nil {
		t.Fatalf("%+v", err)
	}

	session := run(first).Get("x-test-session")
	if session == "" {
		t.Fatalf("the provider received no session header")
	}

	if strings.Contains(session, first) {
		t.Errorf("the session header %q carries the identifier of the workspace", session)
	}

	if again := run(first).Get("x-test-session"); again != session {
		t.Errorf("the session changed along a conversation: %q then %q", session, again)
	}

	second := createWorkspace(t, a.client, a.storage.ID, "Achats")
	if status, body := a.client.Raw(http.MethodPatch, "/api/workspaces/"+second, map[string]string{"model_id": a.modelID}); status != http.StatusOK {
		t.Fatalf("selecting the model answered %d: %s", status, body)
	}

	if other := run(second).Get("x-test-session"); other == "" || other == session {
		t.Errorf("another workspace sent the session %q, the first one %q", other, session)
	}
}
