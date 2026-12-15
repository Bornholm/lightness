package http_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/bornholm/lightness/internal/testkit"
)

type markOut struct {
	Mark struct {
		AfterSeq int    `json:"after_seq"`
		Kind     string `json:"kind"`
	} `json:"mark"`
}

// TestCommands_ResetAndCompact covers /reset and /compact: the agent
// forgets or gets a summary, the history stays stored and shows where.
func TestCommands_ResetAndCompact(t *testing.T) {
	a := newAgentApp(t, 64000)

	command := func(name string) (int, markOut, testkit.APIError) {
		t.Helper()

		var (
			out     markOut
			refused testkit.APIError
		)

		status, body := a.client.Raw(http.MethodPost, "/api/workspaces/"+a.ws+"/"+name, nil)
		if status == http.StatusOK {
			mustDecode(t, body, &out)
		} else {
			mustDecode(t, body, &refused)
		}

		return status, out, refused
	}

	// Nothing to forget nor to summarize in an empty conversation.
	if status, _, refused := command("reset"); status != http.StatusUnprocessableEntity || refused.Error.Code != "nothing_to_do" {
		t.Fatalf("a reset of an empty conversation answered %d %+v", status, refused)
	}

	if status, _, refused := command("compact"); status != http.StatusUnprocessableEntity || refused.Error.Code != "nothing_to_do" {
		t.Fatalf("a compaction of an empty conversation answered %d %+v", status, refused)
	}

	for i := range 2 {
		a.llm.Script(testkit.Reply{Content: fmt.Sprintf("réponse %d", i)})
		a.step(a.start(fmt.Sprintf("question %d", i)))
	}

	// /compact: the model of the workspace writes the summary, which the
	// next turn gets instead of the messages.
	a.llm.Script(testkit.Reply{Content: "RÉSUMÉ DEMANDÉ"})

	status, compacted, refused := command("compact")
	if status != http.StatusOK || compacted.Mark.Kind != "compact" || compacted.Mark.AfterSeq != 4 {
		t.Fatalf("compact answered %d %+v %+v", status, compacted, refused)
	}

	a.llm.Script(testkit.Reply{Content: "après résumé"})
	a.step(a.start("question 2"))

	sent := fmt.Sprint(a.sent(len(a.llm.Calls()) - 1))
	if !strings.Contains(sent, "RÉSUMÉ DEMANDÉ") || strings.Contains(sent, "question 0") || !strings.Contains(sent, "question 2") {
		t.Errorf("after /compact, the model did not get the summary and the new message: %s", sent)
	}

	// /reset: the agent forgets everything, the summary included, and what
	// it read.
	reads := map[string]string{"/home/user/rapport.md": sha("v1")}
	if status, _ := a.client.Raw(http.MethodPut, "/api/workspaces/"+a.ws+"/agent-state", map[string]any{"reads": reads, "cwd": "/home/user/data"}); status != http.StatusNoContent {
		t.Fatalf("saving the agent state answered %d", status)
	}

	status, reset, refused := command("reset")
	if status != http.StatusOK || reset.Mark.Kind != "reset" || reset.Mark.AfterSeq != 6 {
		t.Fatalf("reset answered %d %+v %+v", status, reset, refused)
	}

	if status, _, refused := command("reset"); status != http.StatusUnprocessableEntity || refused.Error.Code != "nothing_to_do" {
		t.Errorf("a second reset answered %d %+v", status, refused)
	}

	a.llm.Script(testkit.Reply{Content: "nouveau départ"})
	a.step(a.start("question 3"))

	sent = fmt.Sprint(a.sent(len(a.llm.Calls()) - 1))
	if strings.Contains(sent, "RÉSUMÉ DEMANDÉ") || strings.Contains(sent, "question 2") || !strings.Contains(sent, "question 3") {
		t.Errorf("after /reset, the model still sees the past: %s", sent)
	}

	// The history is whole, the marks say where, the reads are gone.
	session := a.session("tab")
	if len(session.Messages) != 8 {
		t.Errorf("the stored history was altered: %d messages", len(session.Messages))
	}

	if len(session.Marks) != 2 || session.Marks[0].Kind != "compact" || session.Marks[0].AfterSeq != 4 || session.Marks[1].Kind != "reset" || session.Marks[1].AfterSeq != 6 {
		t.Errorf("the marks: %+v", session.Marks)
	}

	if len(session.State.Reads) != 0 || session.State.Dir != "/home/user/data" {
		t.Errorf("after /reset, the agent state: %+v", session.State)
	}

	// A command waits for the end of a turn.
	a.llm.Script(testkit.Reply{Content: "jamais lu"})
	a.start("question 4")

	if status, _, refused := command("reset"); status != http.StatusConflict || refused.Error.Code != "turn_in_progress" {
		t.Errorf("a reset during a turn answered %d %+v", status, refused)
	}
}

func mustDecode(t *testing.T, body []byte, into any) {
	t.Helper()

	if err := json.Unmarshal(body, into); err != nil {
		t.Fatalf("decoding %s: %v", body, err)
	}
}
