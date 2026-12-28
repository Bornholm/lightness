package http_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bornholm/lightness/internal/core/service"
	httpserver "github.com/bornholm/lightness/internal/http"
	"github.com/bornholm/lightness/internal/testkit"
)

// A refusal of the provider before anything came is tried again, a little
// later each time, and the tab is told; once the retries are spent, the
// turn fails with what the provider said.
func TestProviderFailures(t *testing.T) {
	defer func(delay time.Duration) { service.ProviderRetryDelay = delay }(service.ProviderRetryDelay)
	service.ProviderRetryDelay = 10 * time.Millisecond

	a := newAgentApp(t, 8000)

	a.llm.Script(
		testkit.Reply{Status: http.StatusServiceUnavailable},
		testkit.Reply{Status: http.StatusTooManyRequests},
		testkit.Reply{Status: http.StatusBadGateway},
		testkit.Reply{Content: "Me voilà."},
	)

	turn := a.start("Bonjour")
	out := a.step(turn)

	if out.Turn.Status != "done" || out.Text != "Me voilà." {
		t.Fatalf("passing refusals were not retried: %+v", out)
	}

	var retries []service.Retry

	for _, event := range testkit.ParseSSE(out.Raw) {
		var delta service.Delta
		if event.Name == "delta" && json.Unmarshal(event.Data, &delta) == nil && delta.Retry != nil {
			retries = append(retries, *delta.Retry)
		}
	}

	if len(retries) != 3 || retries[0].Attempt != 1 || retries[2].Attempt != 3 || retries[0].Of != service.ProviderRetries ||
		!strings.Contains(retries[1].Reason, "HTTP 429") || retries[2].DelayMS < retries[0].DelayMS {
		t.Errorf("the tab was not told of the retries: %+v", retries)
	}

	// Past the retries, the turn fails.
	failures := make([]testkit.Reply, service.ProviderRetries+1)
	for i := range failures {
		failures[i] = testkit.Reply{Status: http.StatusServiceUnavailable}
	}

	a.llm.Script(failures...)
	calls := len(a.llm.Calls())

	// The notices of the retries opened the stream: the failure comes as
	// an error event of an answer in 200.
	if out := a.step(a.start("Toujours là ?")); out.Status != http.StatusOK || out.Turn.Status == "done" || out.Error.Error.Code == "" {
		t.Fatalf("a provider that never answers did not fail the turn: %+v", out)
	}

	if got := len(a.llm.Calls()) - calls; got != service.ProviderRetries+1 {
		t.Errorf("the request was sent %d times, want %d", got, service.ProviderRetries+1)
	}

	if session := a.session("observer"); session.Turn == nil || session.Turn.Status != "failed" || !strings.Contains(session.Turn.Error, "HTTP 503") {
		t.Fatalf("the turn the provider kept refusing: %+v", session.Turn)
	}

	// A refusal that is not passing is not retried, and the turn keeps its
	// status, not the body, which may quote the request.
	a.llm.Script(testkit.Reply{Status: http.StatusBadRequest})
	calls = len(a.llm.Calls())

	failed := a.start("Encore")
	a.step(failed)

	if got := len(a.llm.Calls()) - calls; got != 1 {
		t.Errorf("a 400 was sent %d times", got)
	}

	session := a.session("observer")
	if session.Turn == nil || session.Turn.Status != "failed" || !strings.Contains(session.Turn.Error, "HTTP 400") || strings.Contains(session.Turn.Error, "scripted failure") {
		t.Fatalf("the failed turn: %+v", session.Turn)
	}
}

// A spent quota or subscription is named as such at once, on the page as in the
// history: it does not pass in half a minute, so it is not tried again.
func TestProviderLimitReached(t *testing.T) {
	a := newAgentApp(t, 8000)

	for name, reply := range map[string]testkit.Reply{
		"payment required": {Status: http.StatusPaymentRequired},
		"spent plan":       {Status: http.StatusTooManyRequests, ErrorCode: "plan_exhausted"},
		"in the stream":    {ErrorCode: "insufficient_quota"},
	} {
		a.llm.Script(reply)
		calls := len(a.llm.Calls())
		out := a.step(a.start("Bonjour"))

		if got := len(a.llm.Calls()) - calls; got != 1 {
			t.Errorf("%s: sent %d times", name, got)
		}

		session := a.session("observer")
		if session.Turn == nil || session.Turn.Status != "failed" {
			t.Fatalf("%s: %+v", name, session.Turn)
		}
		for where, message := range map[string]string{"page": out.Error.Error.Message, "history": session.Turn.Error} {
			if !strings.Contains(message, "la limite d'usage ou les crédits") || !strings.Contains(message, "ne sont pas en cause") || strings.Contains(message, "scripted failure") {
				t.Errorf("%s, %s: %q", name, where, message)
			}
		}
	}
}

// A stream that stays silent too long fails the turn instead of holding
// it forever.
func TestStreamIdle(t *testing.T) {
	defer func(idle time.Duration) { service.StreamIdleTimeout = idle }(service.StreamIdleTimeout)
	service.StreamIdleTimeout = 200 * time.Millisecond

	a := newAgentApp(t, 8000)
	a.llm.Script(testkit.Reply{Content: "Trop tard.", Stall: 5 * time.Second})

	turn := a.start("Bonjour")

	started := time.Now()
	a.step(turn)

	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Errorf("the silent stream was held %v", elapsed)
	}

	session := a.session("observer")
	if session.Turn == nil || session.Turn.Status != "failed" || !strings.Contains(session.Turn.Error, "n'a rien envoyé") {
		t.Fatalf("the silent turn: %+v", session.Turn)
	}
}

// The reasoning of the model reaches the tab as it comes, and so does the
// progress of a tool call being written.
func TestStreamActivity(t *testing.T) {
	a := newAgentApp(t, 8000)
	a.llm.Script(testkit.Reply{
		Reasoning: "Je regarde d'abord les fichiers.",
		ToolCalls: []testkit.ReplyToolCall{{ID: "c1", Name: "list_dir", Arguments: `{"path":"."}`}},
	})

	turn := a.start("Qu'y a-t-il ?")
	out := a.step(turn)

	var reasoning, tool string
	for _, event := range testkit.ParseSSE(out.Raw) {
		if event.Name != "delta" {
			continue
		}

		var delta struct {
			Reasoning string `json:"reasoning"`
			Tool      string `json:"tool"`
			ToolChars int    `json:"tool_chars"`
		}
		_ = json.Unmarshal(event.Data, &delta)
		reasoning += delta.Reasoning

		if delta.Tool != "" && delta.ToolChars > 0 {
			tool = delta.Tool
		}
	}

	if reasoning != "Je regarde d'abord les fichiers." || tool != "list_dir" {
		t.Fatalf("the activity of the step: reasoning %q, tool %q", reasoning, tool)
	}
}

// A message of the user edited and sent again: the conversation restarts
// from it, and what followed is gone, for the tab as for the model.
func TestRewind(t *testing.T) {
	a := newAgentApp(t, 8000)

	a.llm.Script(testkit.Reply{Content: "Réponse un."})
	a.step(a.start("Question un"))
	a.llm.Script(testkit.Reply{Content: "Réponse deux."})
	a.step(a.start("Question deux"))

	before := a.session("tab").Messages
	if len(before) != 4 {
		t.Fatalf("messages before: %d", len(before))
	}

	start := func(content string, rewind int) (int, []byte) {
		return a.client.Raw(http.MethodPost, "/api/workspaces/"+a.ws+"/turns", map[string]any{"content": content, "holder": "tab", "rewind": rewind})
	}

	// An answer of the agent is not a message to edit.
	if status, body := start("Non", before[1].Seq); status != http.StatusUnprocessableEntity {
		t.Fatalf("rewinding to an answer answered %d %s", status, body)
	}

	a.llm.Script(testkit.Reply{Content: "Réponse un bis."})

	status, body := start("Question un, mieux dite", before[0].Seq)
	if status != http.StatusCreated {
		t.Fatalf("the rewind answered %d %s", status, body)
	}

	var started struct {
		Turn turnOut `json:"turn"`
	}
	mustDecode(t, body, &started)
	a.step(started.Turn.ID)

	var contents []string
	for _, message := range a.session("tab").Messages {
		contents = append(contents, message.Content)
	}

	if got := strings.Join(contents, " | "); got != "Question un, mieux dite | Réponse un bis." {
		t.Fatalf("the conversation after the rewind: %s", got)
	}

	// The model saw only the new message.
	calls := a.llm.Calls()
	last := calls[len(calls)-1]

	seen, _ := json.Marshal(last.Body["messages"])
	if strings.Contains(string(seen), "Question deux") || strings.Contains(string(seen), "Réponse un.") {
		t.Errorf("the model still saw what was removed: %s", seen)
	}
}

// A step that has nothing to send yet keeps its stream alive: a proxy would
// otherwise answer 504 to a model that thinks long before its first word.
func TestStepHeartbeat(t *testing.T) {
	defer func(every time.Duration) { httpserver.StepHeartbeat = every }(httpserver.StepHeartbeat)
	httpserver.StepHeartbeat = 20 * time.Millisecond

	a := newAgentApp(t, 8000)
	a.llm.Script(testkit.Reply{Content: "Après réflexion.", Stall: 300 * time.Millisecond})

	out := a.step(a.start("Réfléchis"))

	if out.Status != http.StatusOK || out.Turn.Status != "done" || out.Text != "Après réflexion." {
		t.Fatalf("the step: %+v", out)
	}

	if !strings.Contains(string(out.Raw), ": keepalive\n\n") {
		t.Errorf("the silent stream had no heartbeat: %q", out.Raw)
	}

	// A step refused at once keeps its status: no heartbeat came before.
	if out := a.step("no-such-turn"); out.Status == http.StatusOK {
		t.Errorf("a step of an unknown turn answered %d", out.Status)
	}
}

// A step sent again while the first still runs follows it: the model is
// asked once, and both get its answer.
func TestConcurrentSteps(t *testing.T) {
	a := newAgentApp(t, 8000)
	a.llm.Script(testkit.Reply{Content: "Une seule fois.", Stall: 300 * time.Millisecond}, testkit.Reply{Content: "Deux fois !"})

	turn := a.start("Bonjour")
	calls := len(a.llm.Calls())

	outs := make(chan stepOut, 2)
	for range 2 {
		go func() { outs <- a.stepBody(turn, stepBody{Holder: "tab"}) }()
	}

	for range 2 {
		if out := <-outs; len(out.Messages) != 1 || out.Messages[0].Content != "Une seule fois." || out.Turn.Status != "done" {
			t.Errorf("a step: %+v", out)
		}
	}
	if got := len(a.llm.Calls()) - calls; got != 1 {
		t.Errorf("the model was asked %d times", got)
	}
}
