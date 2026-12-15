package http_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/internal/testkit"
)

// A refusal of the provider before anything came is tried once more; a
// second one fails the turn with what the provider said.
func TestProviderFailures(t *testing.T) {
	defer func(delay time.Duration) { service.ProviderRetryDelay = delay }(service.ProviderRetryDelay)
	service.ProviderRetryDelay = 10 * time.Millisecond

	a := newAgentApp(t, 8000)

	a.llm.Script(testkit.Reply{Status: http.StatusServiceUnavailable}, testkit.Reply{Content: "Me voilà."})

	turn := a.start("Bonjour")
	if out := a.step(turn); out.Turn.Status != "done" || out.Text != "Me voilà." {
		t.Fatalf("a passing refusal was not retried: %+v", out)
	}

	// A refusal that is not passing is not retried, and the turn keeps its
	// status, not the body, which may quote the request.
	a.llm.Script(testkit.Reply{Status: http.StatusBadRequest})
	calls := len(a.llm.Calls())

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
