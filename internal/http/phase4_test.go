package http_test

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/internal/testkit"
)

// pack builds the package of an extension.
func pack(t *testing.T, manifest map[string]any, files map[string]string) []byte {
	t.Helper()

	var buffer bytes.Buffer

	archive := zip.NewWriter(&buffer)
	encoded, _ := json.Marshal(manifest)

	all := map[string]string{"manifest.json": string(encoded), "index.html": "<!doctype html><script src=\"main.js\"></script>", "main.js": "// extension"}
	for name, content := range files {
		all[name] = content
	}

	for name, content := range all {
		entry, err := archive.Create(name)
		if err != nil {
			t.Fatalf("%+v", err)
		}

		_, _ = entry.Write([]byte(content))
	}

	if err := archive.Close(); err != nil {
		t.Fatalf("%+v", err)
	}

	return buffer.Bytes()
}

func quizManifest(version string, capabilities ...string) map[string]any {
	return map[string]any{
		"id": "qcm", "name": "QCM", "version": version, "sdk": "1", "entry": "index.html",
		"capabilities": capabilities,
		"contributions": map[string]any{
			"tools": []any{
				map[string]any{
					"name": "ask", "description": "Ask the user to choose among options.", "kind": "interaction", "blocking": true,
					"parameters": map[string]any{
						"type": "object", "required": []string{"question", "choices"}, "additionalProperties": false,
						"properties": map[string]any{
							"question": map[string]any{"type": "string"},
							"choices": map[string]any{"type": "array", "minItems": 2, "items": map[string]any{
								"type": "object", "required": []string{"id", "label"},
								"properties": map[string]any{"id": map[string]any{"type": "string"}, "label": map[string]any{"type": "string"}},
							}},
						},
					},
					"response_schema": map[string]any{
						"type": "object", "required": []string{"selected"}, "additionalProperties": false,
						"properties": map[string]any{"selected": map[string]any{
							"type": "array", "minItems": 1, "maxItems": 1, "items": map[string]any{"enum": map[string]any{"$args": "/choices/*/id"}},
						}},
					},
				},
				map[string]any{
					"name": "show", "description": "Show a note to the user.", "kind": "interaction",
					"parameters": map[string]any{"type": "object", "required": []string{"text"}, "properties": map[string]any{"text": map[string]any{"type": "string"}}},
				},
			},
		},
	}
}

// install installs and approves an extension, and allows it to analysts.
func (a *agentApp) install(archive []byte) *model.Extension {
	a.T.Helper()

	extensions := &service.Extensions{Store: a.Store}

	extension, err := extensions.Install(a.T.Context(), archive)
	if err != nil {
		a.T.Fatalf("%+v", err)
	}

	if err := extensions.Approve(a.T.Context(), extension.ID); err != nil {
		a.T.Fatalf("%+v", err)
	}

	a.PublishPolicy("analyst", model.PolicyDocument{
		Storages:      model.ListRule{Allow: []string{a.storage.ID}},
		Models:        model.ListRule{Allow: []string{a.modelID}},
		Tools:         model.ListRule{Allow: allTools},
		ShellCommands: model.ListRule{Allow: []string{model.Wildcard}},
		Extensions:    model.ListRule{Allow: []string{extension.ID}},
	})

	return extension
}

type interactionOut struct {
	ID       string          `json:"id"`
	CallID   string          `json:"call_id"`
	Tool     string          `json:"tool"`
	Blocking bool            `json:"blocking"`
	Status   string          `json:"status"`
	Request  json.RawMessage `json:"request"`
	Schema   json.RawMessage `json:"schema"`
	Response json.RawMessage `json:"response"`
	Renderer string          `json:"renderer_version"`
}

type phase4Session struct {
	Messages     []msgJSON        `json:"messages"`
	Turn         *turnOut         `json:"turn"`
	Interactions []interactionOut `json:"interactions"`
	Extensions   []struct {
		ID           string   `json:"id"`
		URL          string   `json:"url"`
		Capabilities []string `json:"capabilities"`
	} `json:"extensions"`
	Tools []struct {
		Spec struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"spec"`
		Side      string `json:"side"`
		Extension string `json:"extension"`
	} `json:"tools"`
	State struct {
		Reads map[string]string `json:"reads"`
	} `json:"state"`
}

func (a *agentApp) session4(holder string) phase4Session {
	a.T.Helper()

	var out phase4Session
	if status := a.client.JSON(http.MethodGet, "/api/workspaces/"+a.ws+"/session?holder="+holder, nil, &out); status != http.StatusOK {
		a.T.Fatalf("session answered %d", status)
	}

	return out
}

type answerOut struct {
	Interaction interactionOut   `json:"interaction"`
	Message     msgJSON          `json:"message"`
	Turn        turnOut          `json:"turn"`
	Replayed    bool             `json:"replayed"`
	Error       testkit.APIError `json:"-"`
}

func (a *agentApp) interact(id, verb string, response any) (int, answerOut) {
	a.T.Helper()

	body := map[string]any{"holder": "tab-2"}
	if response != nil {
		body["response"] = response
	}

	status, raw := a.client.Raw(http.MethodPost, "/api/workspaces/"+a.ws+"/interactions/"+id+"/"+verb, body)

	var out answerOut
	_ = json.Unmarshal(raw, &out)
	_ = json.Unmarshal(raw, &out.Error)

	return status, out
}

const quizCall = `{"question":"Quel format ?","choices":[{"id":"pdf","label":"PDF"},{"id":"md","label":"Markdown"}]}`

// AC-08: a pending question survives a reconnection, the same valid answer
// sent twice is recorded once, and the turn resumes once.
func TestAC08_InteractionAnsweredOnce(t *testing.T) {
	a := newAgentApp(t, 8000)
	a.install(pack(t, quizManifest("1.0.0", "interactions"), nil))

	a.llm.Script(testkit.Reply{ToolCalls: []testkit.ReplyToolCall{{ID: "c1", Name: "qcm_ask", Arguments: quizCall}}})

	turn := a.start("Prépare le rapport")

	asked := a.step(turn)
	if asked.Turn.Status != "waiting_interaction" {
		t.Fatalf("the turn should wait for the answer: %.300s", asked.Raw)
	}

	// The turn waits: no step goes to the model.
	if again := a.step(turn); again.Status != http.StatusConflict || again.Error.Error.Code != "waiting_interaction" {
		t.Fatalf("a step while waiting answered %d %.300s", again.Status, again.Raw)
	}

	// The user comes back in another tab: the question is still there.
	session := a.session4("tab-2")
	if session.Turn.Status != "waiting_interaction" || len(session.Interactions) != 1 {
		t.Fatalf("the reconnection lost the question: %+v", session)
	}

	question := session.Interactions[0]
	if question.Status != "pending" || !question.Blocking || question.Renderer != "1.0.0" || !strings.Contains(string(question.Schema), `"pdf"`) {
		t.Fatalf("unexpected interaction: %+v", question)
	}

	// An invalid answer does not resume the turn.
	for _, invalid := range []any{map[string]any{"selected": []string{"docx"}}, map[string]any{"selected": []string{}}, map[string]any{}} {
		if status, out := a.interact(question.ID, "answer", invalid); status != http.StatusUnprocessableEntity || out.Error.Error.Code != "invalid_response" {
			t.Fatalf("an invalid answer answered %d %+v", status, out.Error)
		}
	}

	if still := a.session4("tab-2"); still.Turn.Status != "waiting_interaction" || still.Interactions[0].Status != "pending" {
		t.Fatalf("an invalid answer changed the state: %+v", still.Turn)
	}

	// The same valid answer, twice at once.
	answer := map[string]any{"selected": []string{"pdf"}}

	var (
		wait    sync.WaitGroup
		results [2]answerOut
		codes   [2]int
	)

	for i := range 2 {
		wait.Add(1)

		go func() {
			defer wait.Done()

			codes[i], results[i] = a.interact(question.ID, "answer", answer)
		}()
	}

	wait.Wait()

	if codes[0] != http.StatusOK || codes[1] != http.StatusOK {
		t.Fatalf("the answers were answered %d and %d", codes[0], codes[1])
	}

	if results[0].Replayed == results[1].Replayed {
		t.Errorf("exactly one of the two submissions should be a replay: %v %v", results[0].Replayed, results[1].Replayed)
	}

	if results[0].Message.ID != results[1].Message.ID {
		t.Errorf("the two submissions returned different results")
	}

	// A third one, later, changes nothing either. A different answer is
	// refused.
	if status, out := a.interact(question.ID, "answer", answer); status != http.StatusOK || !out.Replayed {
		t.Errorf("a late replay answered %d replayed=%v", status, out.Replayed)
	}

	if status, out := a.interact(question.ID, "answer", map[string]any{"selected": []string{"md"}}); status != http.StatusConflict || out.Error.Error.Code != "interaction_closed" {
		t.Errorf("another answer answered %d %+v", status, out.Error)
	}

	// The turn resumes once: the model gets the answer and finishes.
	for i := range 2 {
		if results[i].Turn.Status != "running" {
			t.Fatalf("the turn did not resume: %+v", results[i].Turn)
		}
	}

	a.llm.Script(testkit.Reply{Content: "Ce sera un PDF."})

	if done := a.step(turn); done.Turn.Status != "done" || done.Text != "Ce sera un PDF." {
		t.Fatalf("the resumed step: %.300s", done.Raw)
	}

	if sent := fmt.Sprint(a.sent(len(a.llm.Calls()) - 1)); !strings.Contains(sent, `selected`) {
		t.Errorf("the model did not receive the answer")
	}

	after := a.session4("tab-2")

	events := 0
	for _, message := range after.Messages {
		if message.Role == "tool" && message.ToolCallID == "c1" {
			events++

			if message.Content != `{"selected":["pdf"]}` {
				t.Errorf("unexpected recorded answer: %s", message.Content)
			}
		}
	}

	if events != 1 {
		t.Errorf("expected one answer event, got %d", events)
	}

	if after.Turn.Status != "done" || after.Interactions[0].Status != "answered" {
		t.Fatalf("unexpected final state: %+v %+v", after.Turn, after.Interactions[0])
	}
}

// EXT-04, EXT-05: cancelling closes the wait, a request that expects no
// answer does not block, and wrong arguments never reach the user.
func TestInteraction_CancelNonBlockingAndInvalid(t *testing.T) {
	a := newAgentApp(t, 8000)
	a.install(pack(t, quizManifest("1.0.0", "interactions"), nil))

	a.llm.Script(testkit.Reply{ToolCalls: []testkit.ReplyToolCall{
		{ID: "c1", Name: "qcm_show", Arguments: `{"text":"Voici le plan"}`},
		{ID: "c2", Name: "qcm_ask", Arguments: `{"question":"?","choices":[{"id":"a","label":"A"}]}`},
		{ID: "c3", Name: "qcm_ask", Arguments: quizCall},
	}})

	turn := a.start("Montre et demande")

	asked := a.step(turn)
	if asked.Turn.Status != "waiting_interaction" {
		t.Fatalf("the turn should wait: %.300s", asked.Raw)
	}

	session := a.session4("tab")
	if len(session.Interactions) != 2 {
		t.Fatalf("expected the note and one question, got %+v", session.Interactions)
	}

	results := map[string]msgJSON{}
	for _, message := range session.Messages {
		if message.Role == "tool" {
			results[message.ToolCallID] = message
		}
	}

	if results["c1"].ToolStatus != "ok" {
		t.Errorf("the note should be answered at once: %+v", results["c1"])
	}

	if results["c2"].ToolStatus != "error" || !strings.Contains(results["c2"].Content, "not shown") {
		t.Errorf("a question with wrong arguments should be an error for the model: %+v", results["c2"])
	}

	var question interactionOut
	for _, interaction := range session.Interactions {
		if interaction.CallID == "c3" {
			question = interaction
		}
	}

	// The same holder reloads its tab: the question still stands.
	if reloaded := a.session4("tab"); reloaded.Turn.Status != "waiting_interaction" {
		t.Fatalf("reloading the tab closed the question: %+v", reloaded.Turn)
	}

	status, cancelled := a.interact(question.ID, "cancel", nil)
	if status != http.StatusOK || cancelled.Interaction.Status != "cancelled" || cancelled.Turn.Status != "running" {
		t.Fatalf("cancelling answered %d %+v", status, cancelled)
	}

	if status, again := a.interact(question.ID, "cancel", nil); status != http.StatusOK || !again.Replayed {
		t.Errorf("cancelling twice answered %d replayed=%v", status, again.Replayed)
	}

	if status, late := a.interact(question.ID, "answer", map[string]any{"selected": []string{"pdf"}}); status != http.StatusConflict {
		t.Errorf("answering a cancelled question answered %d %+v", status, late)
	}

	a.llm.Script(testkit.Reply{Content: "Très bien."})

	if done := a.step(turn); done.Turn.Status != "done" {
		t.Fatalf("the turn did not finish after the cancellation: %.300s", done.Raw)
	}

	// Stopping a turn closes what it awaited.
	a.llm.Script(testkit.Reply{ToolCalls: []testkit.ReplyToolCall{{ID: "c4", Name: "qcm_ask", Arguments: quizCall}}})

	second := a.start("Encore")
	a.step(second)

	if status, _ := a.client.Raw(http.MethodPost, "/api/workspaces/"+a.ws+"/turns/"+second+"/stop", nil); status != http.StatusOK {
		t.Fatalf("stop answered %d", status)
	}

	stopped := a.session4("tab")

	last := stopped.Interactions[len(stopped.Interactions)-1]
	if last.Status != "cancelled" || stopped.Turn.Status != "interrupted" {
		t.Fatalf("stopping left the question open: %+v %+v", last, stopped.Turn)
	}

	if status, _ := a.interact(last.ID, "answer", map[string]any{"selected": []string{"pdf"}}); status != http.StatusConflict {
		t.Errorf("answering after a stop answered %d", status)
	}
}

// EXT-01, EXT-03: an extension is installed in a precise version, runs with
// what was approved, and a version asking for more waits.
func TestExtension_Lifecycle(t *testing.T) {
	a := newAgentApp(t, 8000)
	admin := a.Login(testkit.Verified(testkit.AdminEmail))

	upload := func(archive []byte) string {
		t.Helper()

		var body bytes.Buffer

		form := multipart.NewWriter(&body)
		_ = form.WriteField("_csrf", admin.CSRF)

		part, _ := form.CreateFormFile("package", "extension.zip")
		_, _ = part.Write(archive)
		_ = form.Close()

		res := admin.Do(http.MethodPost, "/admin/extensions", form.FormDataContentType(), &body)
		defer func() { _ = res.Body.Close() }()

		_, page := admin.Raw(http.MethodGet, "/admin/extensions", nil)

		return string(page)
	}

	if page := upload(pack(t, quizManifest("1.0.0", "interactions"), nil)); !strings.Contains(page, "En attente") {
		t.Fatalf("a new extension should wait for approval")
	}

	// Installed is not usable: it needs the approval, then the policy.
	if session := a.session4("tab"); len(session.Extensions) != 0 {
		t.Fatalf("an extension runs before its approval")
	}

	admin.Form("/admin/extensions/approve", url.Values{"id": {"qcm"}})

	if session := a.session4("tab"); len(session.Extensions) != 0 {
		t.Fatalf("an extension runs for a role the policy does not allow")
	}

	a.PublishPolicy("analyst", model.PolicyDocument{
		Storages: model.ListRule{Allow: []string{a.storage.ID}}, Models: model.ListRule{Allow: []string{a.modelID}},
		Tools: model.ListRule{Allow: allTools}, Extensions: model.ListRule{Allow: []string{"qcm"}},
	})

	session := a.session4("tab")
	if len(session.Extensions) != 1 || session.Extensions[0].Capabilities[0] != "interactions" {
		t.Fatalf("the approved extension is not offered: %+v", session.Extensions)
	}

	names := map[string]string{}
	for _, tool := range session.Tools {
		names[tool.Spec.Name] = tool.Side
	}

	if names["qcm_ask"] != "interaction" {
		t.Errorf("the tool of the extension is not in the catalog: %v", names)
	}

	// The files are served in a frame without origin nor network.
	anonymous := &http.Client{}

	res, err := anonymous.Get(a.Server.URL + session.Extensions[0].URL)
	if err != nil {
		t.Fatalf("%+v", err)
	}
	_ = res.Body.Close()

	csp := res.Header.Get("Content-Security-Policy")
	if res.StatusCode != http.StatusOK || !strings.Contains(csp, "sandbox allow-scripts;") || strings.Contains(csp, "allow-same-origin") || !strings.Contains(csp, "connect-src 'none'") {
		t.Errorf("unexpected response for an extension file: %d %q", res.StatusCode, csp)
	}

	// Same capabilities: the update stays approved.
	if page := upload(pack(t, quizManifest("1.0.1", "interactions"), nil)); strings.Contains(page, "En attente") {
		t.Errorf("an update that asks for nothing more should stay approved")
	}

	// The address of the previous version is gone with it.
	if res, err := anonymous.Get(a.Server.URL + session.Extensions[0].URL); err == nil {
		_ = res.Body.Close()

		if res.StatusCode != http.StatusNotFound {
			t.Errorf("the previous version is still served: %d", res.StatusCode)
		}
	}

	// A version that gives a capability up loses it. Asking for it again
	// later is a new request, not a return to what was approved once.
	upload(pack(t, quizManifest("1.0.2", "interactions", "files.read"), nil))
	admin.Form("/admin/extensions/approve", url.Values{"id": {"qcm"}})
	upload(pack(t, quizManifest("1.0.3", "interactions"), nil))

	if extension, err := a.Store.GetExtension(t.Context(), "qcm"); err != nil || len(extension.Approved) != 1 || extension.Approved[0] != "interactions" {
		t.Fatalf("a capability the version gave up is still approved: %+v %v", extension, err)
	}

	// One more capability: back to pending, and out of the sessions.
	if page := upload(pack(t, quizManifest("1.1.0", "interactions", "files.read"), nil)); !strings.Contains(page, "En attente") || !strings.Contains(page, "à approuver") {
		t.Errorf("an update asking for a new capability should wait for approval")
	}

	if session := a.session4("tab"); len(session.Extensions) != 0 {
		t.Errorf("a version that waits for approval runs")
	}

	// What the kernel refuses to install.
	refused := map[string]map[string]any{
		"contribution without its capability": quizManifest("2.0.0"),
		"unknown capability":                  quizManifest("2.0.0", "interactions", "cookies"),
		"another SDK": func() map[string]any {
			m := quizManifest("2.0.0", "interactions")
			m["sdk"] = "9"

			return m
		}(),
	}

	for name, manifest := range refused {
		upload(pack(t, manifest, nil))

		if extension, err := a.Store.GetExtension(t.Context(), "qcm"); err != nil || extension.Version != "1.1.0" {
			t.Errorf("%s: the package was installed: %+v %v", name, extension, err)
		}
	}

	analyst := a.client
	if status, _ := analyst.Raw(http.MethodGet, "/admin/extensions", nil); status != http.StatusNotFound {
		t.Errorf("the extensions administration answered %d to an analyst", status)
	}
}

// AC-07: an extension that fails to summarize, or proposes something the
// kernel refuses, leaves the native strategy in charge. What is awaited
// and what was read stay as they were.
func TestAC07_CompactionByExtension(t *testing.T) {
	a := newAgentApp(t, 8000)

	manifest := quizManifest("1.0.0", "interactions", "compaction")
	manifest["contributions"].(map[string]any)["compaction"] = true
	a.install(pack(t, manifest, nil))

	reads := map[string]string{"/home/user/rapport.md": sha("v1")}
	if status, _ := a.client.Raw(http.MethodPut, "/api/workspaces/"+a.ws+"/agent-state", map[string]any{"reads": reads, "cwd": "/home/user"}); status != http.StatusNoContent {
		t.Fatalf("saving the agent state answered %d", status)
	}

	long := strings.Repeat("donnée ", 620)

	for i := range 4 {
		a.llm.Script(testkit.Reply{Content: fmt.Sprintf("réponse %d", i)})

		if done := a.step(a.start(fmt.Sprintf("question %d %s", i, long))); done.Turn.Status != "done" {
			t.Fatalf("turn %d: %.300s", i, done.Raw)
		}
	}

	turn := a.start("question finale " + long)

	var request struct {
		Needed    bool `json:"needed"`
		UpToSeq   int  `json:"up_to_seq"`
		MaxTokens int  `json:"max_tokens"`
		Messages  []struct {
			Content string `json:"content"`
		} `json:"messages"`
	}

	base := "/api/workspaces/" + a.ws + "/turns/" + turn + "/compaction"
	if status := a.client.JSON(http.MethodGet, base, nil, &request); status != http.StatusOK || !request.Needed || len(request.Messages) == 0 {
		t.Fatalf("the kernel should ask for a summary: %d needed=%v", status, request.Needed)
	}

	propose := func(extension string, upTo int, summary string) (int, string) {
		status, raw := a.client.Raw(http.MethodPost, base, map[string]any{"extension": extension, "up_to_seq": upTo, "summary": summary})

		var failure testkit.APIError
		_ = json.Unmarshal(raw, &failure)

		return status, failure.Error.Code
	}

	// What an extension in error may send.
	bad := []struct {
		name      string
		extension string
		upTo      int
		summary   string
	}{
		{"empty", "qcm", request.UpToSeq, "  "},
		{"too long", "qcm", request.UpToSeq, strings.Repeat("mot ", request.MaxTokens*8)},
		{"its own cut", "qcm", request.UpToSeq + 2, "résumé"},
		{"another extension", "autre", request.UpToSeq, "résumé"},
	}

	for _, c := range bad {
		if status, code := propose(c.extension, c.upTo, c.summary); status != http.StatusUnprocessableEntity || code != "invalid_summary" {
			t.Errorf("%s: answered %d %s", c.name, status, code)
		}
	}

	// Nothing was kept: the kernel falls back on its own strategy.
	before := len(a.llm.Calls())
	a.llm.Script(testkit.Reply{Content: "RÉSUMÉ NATIF"}, testkit.Reply{Content: "réponse finale"})

	if done := a.step(turn); done.Turn.Status != "done" || done.Text != "réponse finale" {
		t.Fatalf("the native fallback did not send: %.300s", done.Raw)
	}

	if !strings.Contains(fmt.Sprint(a.sent(before+1)), "RÉSUMÉ NATIF") {
		t.Errorf("the native summary was not used")
	}

	// A valid proposal is used instead of a request to the model.
	a.llm.Script(testkit.Reply{Content: "suite"})
	a.step(a.start("suite " + long))

	turn = a.start("dernière question " + long + long)
	base = "/api/workspaces/" + a.ws + "/turns/" + turn + "/compaction"

	if status := a.client.JSON(http.MethodGet, base, nil, &request); status != http.StatusOK || !request.Needed {
		t.Fatalf("the kernel should ask for a summary again: %d needed=%v", status, request.Needed)
	}

	if status, code := propose("qcm", request.UpToSeq, "RÉSUMÉ DE L'EXTENSION"); status != http.StatusCreated {
		t.Fatalf("a valid summary answered %d %s", status, code)
	}

	before = len(a.llm.Calls())
	a.llm.Script(testkit.Reply{Content: "fin"})

	if done := a.step(turn); done.Text != "fin" {
		t.Fatalf("the step after the proposal: %.300s", done.Raw)
	}

	if got := len(a.llm.Calls()) - before; got != 1 {
		t.Errorf("expected one request to the model, got %d", got)
	}

	if !strings.Contains(fmt.Sprint(a.sent(before)), "RÉSUMÉ DE L'EXTENSION") {
		t.Errorf("the summary of the extension was not sent")
	}

	// A question asked now, then a turn too large to send: the block
	// explains itself and nothing that is structured is lost.
	a.llm.Script(testkit.Reply{ToolCalls: []testkit.ReplyToolCall{{ID: "q1", Name: "qcm_ask", Arguments: quizCall}}})

	waiting := a.start("Pose la question")
	if asked := a.step(waiting); asked.Turn.Status != "waiting_interaction" {
		t.Fatalf("the turn should wait: %.300s", asked.Raw)
	}

	session := a.session4("tab")

	pending := session.Interactions[len(session.Interactions)-1]
	if pending.Status != "pending" {
		t.Fatalf("the question is not pending: %+v", pending)
	}

	if _, out := a.interact(pending.ID, "answer", map[string]any{"selected": []string{"md"}}); out.Turn.Status != "running" {
		t.Fatalf("the answer did not resume the turn: %+v", out)
	}

	a.llm.Script(testkit.Reply{Content: "noté"})
	a.step(waiting)

	blocked := a.step(a.start(strings.Repeat("énorme ", 5000)))
	if blocked.Status != http.StatusUnprocessableEntity || blocked.Error.Error.Code != "context_too_large" || !strings.Contains(string(blocked.Raw), "contexte") {
		t.Fatalf("an oversized turn answered %d %.300s", blocked.Status, blocked.Raw)
	}

	final := a.session4("tab")
	if final.State.Reads["/home/user/rapport.md"] != sha("v1") {
		t.Errorf("the read versions were altered: %v", final.State.Reads)
	}

	if got := final.Interactions[len(final.Interactions)-1]; got.Status != "answered" || string(got.Response) != `{"selected":["md"]}` {
		t.Errorf("the interaction was altered: %+v", got)
	}

	if !strings.HasPrefix(final.Messages[0].Content, "question 0") {
		t.Errorf("the stored history was altered")
	}
}
