package http_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/bornholm/lightness/internal/testkit"
)

// A turn whose tool results alone exceed the context still goes through:
// the oldest results of the turn are left out of the request, the stored
// history keeps them whole, and every call keeps its result message.
func TestCompaction_CurrentTurnTooLarge(t *testing.T) {
	a := newAgentApp(t, 8000)

	big := strings.Repeat("donnée ", 2000) // about 4000 tokens

	a.llm.Script(
		testkit.Reply{ToolCalls: []testkit.ReplyToolCall{
			call("c1", "shell_exec", `{"script":"un"}`),
			call("c2", "shell_exec", `{"script":"deux"}`),
		}},
		testkit.Reply{ToolCalls: []testkit.ReplyToolCall{
			call("c3", "shell_exec", `{"script":"trois"}`),
			call("c4", "shell_exec", `{"script":"quatre"}`),
		}},
		testkit.Reply{Content: "réponse finale"},
	)

	turn := a.start("Cherche dans la bibliothèque")
	if out := a.step(turn); out.Status != http.StatusOK {
		t.Fatalf("the first step answered %d: %.300s", out.Status, out.Raw)
	}

	for i, id := range []string{"c1", "c2"} {
		if status, _, failed := a.result(turn, id, big+string(rune('a'+i))); status != http.StatusOK {
			t.Fatalf("the result %s answered %d: %+v", id, status, failed)
		}
	}

	if out := a.step(turn); out.Status != http.StatusOK {
		t.Fatalf("the second step answered %d: %.300s", out.Status, out.Raw)
	}

	// The first round is already too large for the next step: the model
	// gets placeholders and keeps the pairing of calls and results.
	second := messagesSent(a.sent(1))
	if !strings.Contains(fmt.Sprint(second), trimmedNote) {
		t.Errorf("the second request does not say a result was left out")
	}
	checkPairing(t, second)

	for i, id := range []string{"c3", "c4"} {
		if status, _, failed := a.result(turn, id, big+string(rune('c'+i))); status != http.StatusOK {
			t.Fatalf("the result %s answered %d: %+v", id, status, failed)
		}
	}

	if out := a.step(turn); out.Turn.Status != "done" || out.Text != "réponse finale" {
		t.Fatalf("the step after large results: %d %.500s", out.Status, out.Raw)
	}

	// The results of the current turn alone are too large for the context
	// and there is no history to sum up: the model is asked for no summary.
	if got := len(a.llm.Calls()); got != 3 {
		t.Errorf("expected 3 requests and no summary, got %d", got)
	}

	final := messagesSent(a.sent(len(a.llm.Calls()) - 1))
	if !strings.Contains(fmt.Sprint(final), trimmedNote) {
		t.Errorf("the request does not say a result was left out")
	}
	if !strings.Contains(fmt.Sprint(final), big+"d") {
		t.Errorf("the last result of the turn was not sent whole")
	}
	checkPairing(t, final)

	// The stored history is whole.
	session := a.session("tab")
	if len(session.Messages) != 8 {
		t.Errorf("expected 8 stored messages, got %d", len(session.Messages))
	}
	for i, id := range []string{"c1", "c2", "c3", "c4"} {
		found := false
		for _, m := range session.Messages {
			if m.Content == big+string(rune('a'+i)) {
				found = true
			}
		}
		if !found {
			t.Errorf("the stored result %s was altered", id)
		}
	}
}

// A history that needs a summary and a current turn whose results alone
// exceed the context: the old part is summarized once, the summary is kept,
// the turn is trimmed in the view, and every step goes through.
func TestCompaction_HistoryAndLargeCurrentTurn(t *testing.T) {
	a := newAgentApp(t, 8000)

	long := strings.Repeat("donnée ", 660) // about 1300 tokens

	for i := range 3 {
		a.llm.Script(testkit.Reply{Content: fmt.Sprintf("réponse %d", i)})

		if done := a.step(a.start(fmt.Sprintf("question %d %s", i, long))); done.Text != fmt.Sprintf("réponse %d", i) {
			t.Fatalf("turn %d: %.300s", i, done.Raw)
		}
	}

	before := len(a.llm.Calls())
	big := strings.Repeat("donnée ", 2000) // about 4000 tokens per result

	a.llm.Script(
		testkit.Reply{ToolCalls: []testkit.ReplyToolCall{call("c1", "shell_exec", `{"script":"un"}`), call("c2", "shell_exec", `{"script":"deux"}`)}},
		testkit.Reply{Content: "RÉSUMÉ NATIF"},
		testkit.Reply{Content: "réponse finale"},
	)

	turn := a.start("Cherche " + long)
	if out := a.step(turn); out.Status != http.StatusOK {
		t.Fatalf("the first step answered %d: %.300s", out.Status, out.Raw)
	}

	for i, id := range []string{"c1", "c2"} {
		if status, _, failed := a.result(turn, id, big+string(rune('a'+i))); status != http.StatusOK {
			t.Fatalf("the result %s answered %d: %+v", id, status, failed)
		}
	}

	if out := a.step(turn); out.Turn.Status != "done" || out.Text != "réponse finale" {
		t.Fatalf("the step after large results: %d %.500s", out.Status, out.Raw)
	}

	// One summary request, then the step itself: never a second summary
	// for the same kept messages.
	if got := len(a.llm.Calls()) - before; got != 3 {
		t.Fatalf("expected a summary request, a tool step and a completion, got %d requests", got)
	}

	final := fmt.Sprint(a.sent(len(a.llm.Calls()) - 1))
	if !strings.Contains(final, "RÉSUMÉ NATIF") {
		t.Errorf("the old history was not summarized in the request")
	}
	if !strings.Contains(final, trimmedNote) {
		t.Errorf("the oldest result of the current turn was not trimmed")
	}
	if !strings.Contains(final, big+"b") {
		t.Errorf("the last result of the current turn was not sent whole")
	}

	// The summary is stored once, and the stored history is whole.
	compaction, err := a.Store.LatestCompaction(t.Context(), a.ws)
	if err != nil || compaction.Summary != "RÉSUMÉ NATIF" {
		t.Fatalf("the summary was not kept: %+v %+v", compaction, err)
	}

	session := a.session("tab")
	if len(session.Messages) != 11 {
		t.Errorf("expected 11 stored messages, got %d", len(session.Messages))
	}
	for _, m := range session.Messages {
		if m.Content == trimmedNote {
			t.Errorf("the stored history was altered")
		}
	}
}

// A history slightly over the context and a current turn whose results
// exceed it by themselves: trimming the turn is enough, so the model is
// asked for no summary and none is stored.
func TestCompaction_TrimmedTurnNeedsNoSummary(t *testing.T) {
	a := newAgentApp(t, 8000)

	long := strings.Repeat("donnée ", 660) // about 1300 tokens

	for i := range 3 {
		a.llm.Script(testkit.Reply{Content: fmt.Sprintf("réponse %d", i)})

		if done := a.step(a.start(fmt.Sprintf("question %d %s", i, long))); done.Text != fmt.Sprintf("réponse %d", i) {
			t.Fatalf("turn %d: %.300s", i, done.Raw)
		}
	}

	// The history overflows the context: cut > 0. A very large result,
	// then a small one: trimming the oldest result alone is enough, so
	// no summary is needed.
	big := strings.Repeat("donnée ", 3000)
	small := "petit résultat"

	a.llm.Script(
		testkit.Reply{ToolCalls: []testkit.ReplyToolCall{call("c1", "shell_exec", `{"script":"un"}`), call("c2", "shell_exec", `{"script":"deux"}`)}},
		testkit.Reply{Content: "réponse finale"},
	)

	before := len(a.llm.Calls())

	turn := a.start("Cherche")
	if out := a.step(turn); out.Status != http.StatusOK {
		t.Fatalf("the first step answered %d: %.300s", out.Status, out.Raw)
	}

	if status, _, failed := a.result(turn, "c1", big); status != http.StatusOK {
		t.Fatalf("the result c1 answered %d: %+v", status, failed)
	}
	if status, _, failed := a.result(turn, "c2", small); status != http.StatusOK {
		t.Fatalf("the result c2 answered %d: %+v", status, failed)
	}

	if out := a.step(turn); out.Turn.Status != "done" || out.Text != "réponse finale" {
		t.Fatalf("the step after large results: %d %.300s", out.Status, out.Raw)
	}

	// Trimming the turn was enough: no summary request, and none stored.
	if got := len(a.llm.Calls()) - before; got != 2 {
		t.Fatalf("expected two requests and no summary, got %d", got)
	}

	if compaction, err := a.Store.LatestCompaction(t.Context(), a.ws); err == nil {
		t.Errorf("a summary was stored although none was needed: %+v", compaction)
	}
}

// A history over the context and the current turn kept in the view: the
// trimming alone makes the request fit, so no extension is asked for a
// summary either.
func TestCompaction_RequestIsNotNeededWhenTrimmingSuffices(t *testing.T) {
	a := newAgentApp(t, 8000)

	manifest := quizManifest("1.0.0", "interactions", "compaction")
	manifest["contributions"].(map[string]any)["compaction"] = true
	a.install(pack(t, manifest, nil))

	long := strings.Repeat("donnée ", 660) // about 1300 tokens

	for i := range 3 {
		a.llm.Script(testkit.Reply{Content: fmt.Sprintf("réponse %d", i)})

		if done := a.step(a.start(fmt.Sprintf("question %d %s", i, long))); done.Text != fmt.Sprintf("réponse %d", i) {
			t.Fatalf("turn %d: %.300s", i, done.Raw)
		}
	}

	// The history overflows the context: cut > 0. The huge result of the
	// current turn is trimmed in the view, and the trim makes it fit.
	big := strings.Repeat("donnée ", 3000)

	a.llm.Script(
		testkit.Reply{ToolCalls: []testkit.ReplyToolCall{call("c1", "shell_exec", `{"script":"un"}`), call("c2", "shell_exec", `{"script":"deux"}`)}},
	)

	turn := a.start("Cherche")
	if out := a.step(turn); out.Status != http.StatusOK {
		t.Fatalf("the first step answered %d: %.300s", out.Status, out.Raw)
	}

	if status, _, failed := a.result(turn, "c1", big); status != http.StatusOK {
		t.Fatalf("the result c1 answered %d: %+v", status, failed)
	}
	if status, _, failed := a.result(turn, "c2", "petit résultat"); status != http.StatusOK {
		t.Fatalf("the result c2 answered %d: %+v", status, failed)
	}

	var request struct {
		Needed bool `json:"needed"`
	}

	base := "/api/workspaces/" + a.ws + "/turns/" + turn + "/compaction"
	if status := a.client.JSON(http.MethodGet, base, nil, &request); status != http.StatusOK || request.Needed {
		t.Fatalf("no summary should be needed: %d needed=%v", status, request.Needed)
	}
}

// A history over the context whose kept part, even trimmed, leaves no room
// for a summary: the step is refused without asking the model for one.
func TestCompaction_NoSummaryAskedWhenNoneCanFit(t *testing.T) {
	a := newAgentApp(t, 8000)

	manifest := quizManifest("1.0.0", "interactions", "compaction")
	manifest["contributions"].(map[string]any)["compaction"] = true
	a.install(pack(t, manifest, nil))

	long := strings.Repeat("donnée ", 660) // about 1300 tokens

	for i := range 3 {
		a.llm.Script(testkit.Reply{Content: fmt.Sprintf("réponse %d", i)})

		if done := a.step(a.start(fmt.Sprintf("question %d %s", i, long))); done.Text != fmt.Sprintf("réponse %d", i) {
			t.Fatalf("turn %d: %.300s", i, done.Raw)
		}
	}

	// The history overflows the context: cut > 0. The last result of the
	// turn is never trimmed, and it alone fills the budget.
	big := strings.Repeat("donnée ", 3000)

	a.llm.Script(
		testkit.Reply{ToolCalls: []testkit.ReplyToolCall{call("c1", "shell_exec", `{"script":"un"}`)}},
	)

	turn := a.start("Cherche")
	if out := a.step(turn); out.Status != http.StatusOK {
		t.Fatalf("the first step answered %d: %.300s", out.Status, out.Raw)
	}

	if status, _, failed := a.result(turn, "c1", big); status != http.StatusOK {
		t.Fatalf("the result c1 answered %d: %+v", status, failed)
	}

	before := len(a.llm.Calls())

	refused := a.step(turn)
	if refused.Status != http.StatusUnprocessableEntity || refused.Error.Error.Code != "context_too_large" {
		t.Fatalf("a turn that cannot fit answered %d %.300s", refused.Status, refused.Raw)
	}

	// Keeping the recent messages and the turn leaves no room for a
	// summary: none was asked to the model.
	if calls := len(a.llm.Calls()); calls != before {
		t.Errorf("a summary was asked although it could not be kept: %d requests", calls-before)
	}

}

const trimmedNote = "tool result of the current turn left out"

// checkPairing ensures every tool call of an assistant message has its
// result message in the request, and nothing else.
func checkPairing(t *testing.T, messages []map[string]any) {
	t.Helper()

	calls := map[string]bool{}
	results := map[string]bool{}

	for _, m := range messages {
		role, _ := m["role"].(string)

		if role == "assistant" {
			if raw, ok := m["tool_calls"].([]any); ok {
				for _, item := range raw {
					call, _ := item.(map[string]any)
					if id, ok := call["id"].(string); ok {
						calls[id] = true
					}
				}
			}
		}

		if role == "tool" {
			if id, ok := m["tool_call_id"].(string); ok {
				results[id] = true
			}
		}
	}

	for id := range calls {
		if !results[id] {
			t.Errorf("the call %s has no result in the request", id)
		}
	}
	for id := range results {
		if !calls[id] {
			t.Errorf("the result %s has no call in the request", id)
		}
	}
}

func messagesSent(messages []map[string]any) []map[string]any { return messages }
