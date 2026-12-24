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
// history keeps them whole.
func TestCompaction_CurrentTurnTooLarge(t *testing.T) {
	a := newAgentApp(t, 8000)

	big := strings.Repeat("donnée ", 2000) // about 4000 tokens

	a.llm.Script(
		testkit.Reply{ToolCalls: []testkit.ReplyToolCall{
			call("c1", "shell_exec", `{"script":"un"}`),
			call("c2", "shell_exec", `{"script":"deux"}`),
			call("c3", "shell_exec", `{"script":"trois"}`),
		}},
		testkit.Reply{Content: "réponse finale"},
	)

	turn := a.start("Cherche dans la bibliothèque")
	if out := a.step(turn); out.Status != http.StatusOK {
		t.Fatalf("the first step answered %d: %.300s", out.Status, out.Raw)
	}

	for i, id := range []string{"c1", "c2", "c3"} {
		if status, _, failed := a.result(turn, id, big+string(rune('a'+i))); status != http.StatusOK {
			t.Fatalf("the result %s answered %d: %+v", id, status, failed)
		}
	}

	if out := a.step(turn); out.Turn.Status != "done" || out.Text != "réponse finale" {
		t.Fatalf("the step after large results: %d %.500s", out.Status, out.Raw)
	}

	sent := fmt.Sprint(a.sent(len(a.llm.Calls()) - 1))
	if !strings.Contains(sent, "tool result of the current turn left out") {
		t.Errorf("the request does not say a result was left out")
	}
	if !strings.Contains(sent, big+"c") {
		t.Errorf("the latest result of the turn was not sent whole")
	}

	// The stored history is whole.
	session := a.session("tab")
	if len(session.Messages) != 6 {
		t.Errorf("expected 6 stored messages, got %d", len(session.Messages))
	}
	for i, id := range []string{"c1", "c2", "c3"} {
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
