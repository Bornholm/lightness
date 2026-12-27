package http_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/internal/testkit"
)

// leaveStep asks for a step and goes away while the model thinks, as a phone
// that sleeps does.
func (a *agentApp) leaveStep(turn string) {
	a.T.Helper()

	ctx, cancel := context.WithCancel(a.T.Context())
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.client.Base+"/api/workspaces/"+a.ws+"/turns/"+turn+"/steps", strings.NewReader(`{"holder":"tab","after":0}`))
	if err != nil {
		a.T.Fatalf("%+v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", a.client.CSRF)

	calls, gone := len(a.llm.Calls()), make(chan struct{})

	go func() {
		defer close(gone)

		if res, err := a.client.HTTP.Do(req); err == nil {
			_, _ = io.Copy(io.Discard, res.Body)
			res.Body.Close()
		}
	}()

	a.eventually("the model is asked", func() bool { return len(a.llm.Calls()) > calls })
	cancel()
	<-gone
}

func (a *agentApp) eventually(what string, ok func() bool) {
	a.T.Helper()

	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			a.T.Fatalf("never happened: %s", what)
		}
	}
}

func (a *agentApp) failTurn(turn, reason string) {
	a.T.Helper()

	if err := a.Store.MoveTurn(a.T.Context(), turn, []model.TurnStatus{model.TurnRunning}, model.TurnFailed, reason, time.Now()); err != nil {
		a.T.Fatalf("%+v", err)
	}
}

func (a *agentApp) recorded(role string) int {
	messages, err := a.Store.ListMessages(a.T.Context(), a.ws, 0)
	if err != nil {
		a.T.Fatalf("%+v", err)
	}

	count := 0
	for _, message := range messages {
		if message.Role == role {
			count++
		}
	}

	return count
}

type stepBody struct {
	Holder string `json:"holder"`
	After  int    `json:"after"`
}

// The page leaves while the model thinks: the answer is recorded all the
// same, and the page that comes back gets it, whether the step still runs or
// has ended. The model is asked once.
func TestStepOutlivesThePage(t *testing.T) {
	for _, ended := range []bool{false, true} {
		a := newAgentApp(t, 64000)
		a.llm.Script(
			testkit.Reply{Content: "Je lis.", ToolCalls: []testkit.ReplyToolCall{call("c1", "read_file", `{"path":"a"}`), call("c2", "unknown_tool", `{}`)}, Stall: 200 * time.Millisecond},
			testkit.Reply{Content: "Fini."},
		)

		turn := a.start("lis")
		a.leaveStep(turn)

		if ended {
			a.eventually("the answer is recorded", func() bool { return a.recorded("tool") == 1 })
		}

		out := a.stepBody(turn, stepBody{Holder: "tab"})
		if out.Status != http.StatusOK || out.Turn.Status != "running" || len(out.Messages) != 2 || out.Messages[0].Content != "Je lis." || out.Messages[1].ToolStatus != "refused" {
			t.Fatalf("ended %v, the page that came back got %d %s", ended, out.Status, out.Raw)
		}

		if calls := len(a.llm.Calls()); calls != 1 {
			t.Errorf("ended %v: the model was asked %d times", ended, calls)
		}

		// With the answer, the page goes on: its next step is a new one.
		if status, _, _ := a.result(turn, "c1", "contenu"); status != http.StatusOK {
			t.Fatalf("the result answered %d", status)
		}

		last := a.stepBody(turn, stepBody{Holder: "tab", After: out.Messages[0].Seq})
		if last.Turn.Status != "done" || last.Text != "Fini." {
			t.Fatalf("the next step: %s", last.Raw)
		}

		// The last answer is given again too, though the turn is over.
		if again := a.stepBody(turn, stepBody{Holder: "tab", After: out.Messages[0].Seq}); again.Turn.Status != "done" || len(again.Messages) != 1 || again.Messages[0].Content != "Fini." {
			t.Errorf("the last answer was lost: %d %s", again.Status, again.Raw)
		}

		// Nothing was lost: the refusal stays.
		if none := a.stepBody(turn, stepBody{Holder: "tab", After: last.Messages[0].Seq}); none.Status != http.StatusConflict {
			t.Errorf("a step of a turn that is over answered %d", none.Status)
		}
	}
}

// A phone that closed the page while the model thought opens it again,
// under another name: the turn goes on there, and only there.
func TestStepTakenOnByANewPage(t *testing.T) {
	a := newAgentApp(t, 64000)
	a.llm.Script(testkit.Reply{ToolCalls: []testkit.ReplyToolCall{call("c1", "read_file", `{"path":"a"}`)}, Stall: 200 * time.Millisecond})

	turn := a.start("lis")
	a.leaveStep(turn)

	if session := a.session("tab-2"); session.Turn.Status != "running" {
		t.Fatalf("the turn under way was closed: %+v", session.Turn)
	}

	if old := a.stepBody(turn, stepBody{Holder: "tab"}); old.Status != http.StatusConflict {
		t.Errorf("the page of before still drives the turn: %d %s", old.Status, old.Raw)
	}

	if out := a.stepBody(turn, stepBody{Holder: "tab-2"}); out.Turn.Status != "running" || len(out.Messages) != 1 {
		t.Fatalf("the new page got %d %s", out.Status, out.Raw)
	}

	// The new page has the answer: its tool may have started, a page that
	// opens now does not run it a second time.
	lease(t, a.client, a.ws, "tab-3", true)
	if session := a.session("tab-3"); session.Turn.Status != "interrupted" {
		t.Errorf("a turn whose call may have started was left open: %+v", session.Turn)
	}
}

// A page still attached when another takes the turn on is let go.
func TestStepLetsTheOldPageGo(t *testing.T) {
	a := newAgentApp(t, 64000)
	a.llm.Script(testkit.Reply{Content: "Bonjour.", Stall: 500 * time.Millisecond})

	turn := a.start("salut")
	old := make(chan stepOut, 1)
	go func() { old <- a.stepBody(turn, stepBody{Holder: "tab"}) }()
	a.eventually("the model is asked", func() bool { return len(a.llm.Calls()) == 1 })

	if session := a.session("tab-2"); session.Turn.Status != "running" {
		t.Fatalf("the turn under way was closed: %+v", session.Turn)
	}

	if out := <-old; out.Status != http.StatusConflict {
		t.Errorf("the old page got %d %s", out.Status, out.Raw)
	}

	if out := a.stepBody(turn, stepBody{Holder: "tab-2"}); out.Turn.Status != "done" || out.Text != "Bonjour." {
		t.Errorf("the new page got %d %s", out.Status, out.Raw)
	}
}

// A stop ends a step nobody follows: its answer is not recorded.
func TestStopEndsADetachedStep(t *testing.T) {
	a := newAgentApp(t, 64000)
	a.llm.Script(testkit.Reply{Content: "Trop tard.", Stall: time.Minute})

	turn := a.start("salut")
	a.leaveStep(turn)

	if status, body := a.client.Raw(http.MethodPost, "/api/workspaces/"+a.ws+"/turns/"+turn+"/stop", nil); status != http.StatusOK {
		t.Fatalf("the stop answered %d: %s", status, body)
	}

	// Waits for the step: it ends now, not after the minute of the model.
	started := time.Now()
	a.StopSteps()
	if took := time.Since(started); took > 10*time.Second {
		t.Errorf("the step went on for %v", took)
	}

	if got := a.recorded("assistant"); got != 0 {
		t.Errorf("%d answers were recorded after the stop", got)
	}
}

// Past a while, a step nobody follows is given up.
func TestStepGivenUp(t *testing.T) {
	defer func(after time.Duration) { service.StepAbandonAfter = after }(service.StepAbandonAfter)
	service.StepAbandonAfter = 20 * time.Millisecond

	a := newAgentApp(t, 64000)
	a.llm.Script(testkit.Reply{Content: "Personne.", Stall: time.Minute}, testkit.Reply{Content: "Me revoilà."})

	turn := a.start("salut")
	a.leaveStep(turn)
	time.Sleep(200 * time.Millisecond)

	if out := a.stepBody(turn, stepBody{Holder: "tab"}); out.Turn.Status != "done" || out.Text != "Me revoilà." {
		t.Errorf("the page that came back got %d %s", out.Status, out.Raw)
	}
}

// A provider that fails while the page is away: the page is told why.
func TestStepFailedWithoutThePage(t *testing.T) {
	a := newAgentApp(t, 64000)
	a.llm.Script(testkit.Reply{Content: "Bonjour."})

	turn := a.start("salut")
	a.failTurn(turn, "Le fournisseur du modèle a renvoyé une erreur.")

	out := a.stepBody(turn, stepBody{Holder: "tab"})
	if out.Status != http.StatusConflict || !strings.Contains(string(out.Raw), "a renvoyé une erreur") {
		t.Errorf("the page got %d %s", out.Status, out.Raw)
	}
}

// A page that takes a turn on has the whole delay to come for its step, not
// what the page before left of it.
func TestStepDelayStartsOverForTheNewPage(t *testing.T) {
	defer func(after time.Duration) { service.StepAbandonAfter = after }(service.StepAbandonAfter)
	service.StepAbandonAfter = 2 * time.Second

	a := newAgentApp(t, 64000)
	a.llm.Script(testkit.Reply{Content: "Bonjour.", Stall: 3200 * time.Millisecond})

	turn := a.start("salut")
	a.leaveStep(turn)

	for i := range 10 {
		time.Sleep(250 * time.Millisecond)
		if session := a.session("tab-2"); session.Turn.Status != "running" {
			t.Fatalf("the turn was closed after %d pages: %+v", i+1, session.Turn)
		}
	}

	if out := a.stepBody(turn, stepBody{Holder: "tab-2"}); out.Text != "Bonjour." {
		t.Errorf("the page got %d %s", out.Status, out.Raw)
	}
	if calls := len(a.llm.Calls()); calls != 1 {
		t.Errorf("the model was asked %d times", calls)
	}
}

// brokenWriter is a connection that breaks when the end of a step is written.
type brokenWriter struct{ http.ResponseWriter }

func (w brokenWriter) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "event: message") || strings.Contains(string(p), "event: done") {
		return 0, io.ErrClosedPipe
	}

	return w.ResponseWriter.Write(p)
}

func (w brokenWriter) Flush() { w.ResponseWriter.(http.Flusher).Flush() }

// The connection breaks while the answer is written: no page has it, and the
// next one takes the turn on.
func TestStepLostOnItsWay(t *testing.T) {
	a := newAgentApp(t, 64000)
	a.llm.Script(testkit.Reply{ToolCalls: []testkit.ReplyToolCall{call("c1", "read_file", `{"path":"a"}`)}})

	turn := a.start("lis")

	handler := a.Server.Config.Handler
	a.Server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/steps") {
			w = brokenWriter{w}
		}
		handler.ServeHTTP(w, r)
	})
	a.stepBody(turn, stepBody{Holder: "tab"})
	a.Server.Config.Handler = handler

	if session := a.session("tab-2"); session.Turn.Status != "running" {
		t.Fatalf("the turn was closed though nobody got the answer: %+v", session.Turn)
	}
	if out := a.stepBody(turn, stepBody{Holder: "tab-2"}); len(out.Messages) != 1 || out.Turn.Status != "running" {
		t.Errorf("the new page got %d %s", out.Status, out.Raw)
	}
}

// A page that may not write leaves a turn alone: it takes it on once it has
// the lease.
func TestStepNotTakenWithoutTheLease(t *testing.T) {
	a := newAgentApp(t, 64000)
	a.llm.Script(testkit.Reply{Content: "Bonjour.", Stall: 300 * time.Millisecond}, testkit.Reply{Content: "Encore.", Stall: time.Second})

	turn := a.start("salut")
	lease(t, a.client, a.ws, "tab", true)
	a.leaveStep(turn)

	if session := a.session("tab-2"); session.Turn.Status != "running" {
		t.Fatalf("a reader closed the turn: %+v", session.Turn)
	}
	if out := a.stepBody(turn, stepBody{Holder: "tab"}); out.Turn.Status != "done" {
		t.Fatalf("the writer lost its turn: %d %s", out.Status, out.Raw)
	}

	// Another page writes, though the turn is not its own yet.
	turn = a.start("encore")
	a.leaveStep(turn)
	lease(t, a.client, a.ws, "tab-3", true)

	for _, reader := range []string{"tab-2", "tab"} {
		if session := a.session(reader); session.Turn.Status != "running" {
			t.Fatalf("the reader %s closed the turn: %+v", reader, session.Turn)
		}
	}
	if out := a.stepBody(turn, stepBody{Holder: "tab-2"}); out.Status != http.StatusConflict {
		t.Errorf("a reader drives the turn: %d", out.Status)
	}

	lease(t, a.client, a.ws, "tab-2", true)
	a.session("tab-2")
	if out := a.stepBody(turn, stepBody{Holder: "tab-2"}); out.Turn.Status != "done" || out.Text != "Encore." {
		t.Errorf("the page that took the lease over got %d %s", out.Status, out.Raw)
	}
}

// Pages that open at the same moment: one takes the turn on, and the others
// do not close it.
func TestStepTakenOnByOneOfManyPages(t *testing.T) {
	a := newAgentApp(t, 64000)
	a.llm.Script(testkit.Reply{Content: "Bonjour.", Stall: 700 * time.Millisecond})

	turn := a.start("salut")
	a.leaveStep(turn)

	const pages = 8

	var wait sync.WaitGroup
	for i := range pages {
		wait.Go(func() {
			if session := a.session(fmt.Sprintf("page-%d", i)); session.Turn.Status != "running" {
				t.Errorf("page %d closed the turn: %+v", i, session.Turn)
			}
		})
	}
	wait.Wait()

	drivers := 0
	for i := range pages {
		if out := a.stepBody(turn, stepBody{Holder: fmt.Sprintf("page-%d", i)}); out.Status == http.StatusOK && out.Turn.Status == "done" {
			drivers++
		}
	}
	if drivers != 1 {
		t.Errorf("%d pages drove the turn", drivers)
	}
}

// An answer no page came for is kept a while, not for ever.
func TestStepAnswerKeptAWhile(t *testing.T) {
	defer func(after time.Duration) { service.StepKeepAfter = after }(service.StepKeepAfter)
	service.StepKeepAfter = 20 * time.Millisecond

	a := newAgentApp(t, 64000)
	a.llm.Script(testkit.Reply{ToolCalls: []testkit.ReplyToolCall{call("c1", "read_file", `{"path":"a"}`)}, Stall: 200 * time.Millisecond})

	turn := a.start("lis")
	a.leaveStep(turn)
	a.eventually("the answer is recorded", func() bool { return a.recorded("assistant") == 1 })
	time.Sleep(300 * time.Millisecond)

	if session := a.session("tab-2"); session.Turn.Status != "interrupted" {
		t.Errorf("the answer is still kept: %+v", session.Turn)
	}
}
