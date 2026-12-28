package service

import (
	"context"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/pkg/errors"
)

var (
	// StepAbandonAfter is how long a step goes on without a page to follow
	// it. A phone that sleeps comes back to its answer; past that, the model
	// is no longer paid for nobody.
	StepAbandonAfter = 15 * time.Minute
	// StepKeepAfter is how long an answer no page received waits for one: a
	// page that opens meanwhile takes the turn on instead of closing it.
	StepKeepAfter = time.Hour
)

// errTakenOn refuses a page another one replaced.
func errTakenOn() error {
	return &TurnError{Code: TurnNotRunning, Message: "Cette conversation continue dans une autre page."}
}

var errStepStopped = errors.New("the step was stopped")

// stepRuns holds the steps under way, in one server, by turn. A step belongs
// to its turn, not to the request that asked for it: a page that loses its
// connection asks again and follows the same step.
type stepRuns struct {
	mu     sync.Mutex
	turns  map[string]*stepRun
	closed bool
	all    sync.WaitGroup
}

type stepRun struct {
	turnID string
	cancel context.CancelCauseFunc

	// What follows is guarded by the mutex of the stepRuns.

	deltas []Delta
	// changed is closed, and replaced, when something below or above moves.
	changed chan struct{}
	done    bool
	result  *StepResult
	err     error
	// delivered counts the pages that were still there to get the end.
	delivered int
	// handing counts those the end is being written to.
	handing int
	// replaced tells that another step of the turn, or a stop, came after.
	replaced  bool
	followers int
	// generation goes up when a page takes the turn on: the followers of
	// before are let go.
	generation int
	// takenBy is the page that took the turn on last, if any.
	takenBy string
	// timer gives the step up, or forgets its end, when nobody follows.
	timer *time.Timer
}

func (r *stepRun) notify() {
	close(r.changed)
	r.changed = make(chan struct{})
}

// follow runs a step of a turn, or joins the one under way, and hands its
// deltas over from the first. The step goes on when ctx ends. holder is the
// page that asks, empty when it did not say.
func (s *stepRuns) follow(ctx context.Context, turnID, holder string, step func(ctx context.Context, onDelta func(Delta)) (*StepResult, error), onDelta func(Delta)) (*StepResult, error) {
	s.mu.Lock()

	if s.closed {
		s.mu.Unlock()

		return nil, errors.WithStack(errStepStopped)
	}

	// The end of a step is given again from the store, by a run of its own:
	// it depends on what the page that asks has.
	run := s.turns[turnID]
	takenBy := ""

	// The store may not know yet that another page took the turn on.
	if run != nil && run.takenBy != "" {
		if holder != "" && holder != run.takenBy {
			s.mu.Unlock()

			return nil, errors.WithStack(errTakenOn())
		}
		takenBy = run.takenBy
	}

	if run == nil || run.done {
		if run != nil {
			run.replaced = true
			if run.timer != nil {
				run.timer.Stop()
			}
		}
		run = s.start(ctx, turnID, step)
		run.takenBy = takenBy
	}

	run.followers++
	if run.timer != nil {
		run.timer.Stop()
		run.timer = nil
	}
	generation, next := run.generation, 0

	defer func() {
		run.followers--
		if run.followers == 0 {
			s.leave(run)
		}
		s.mu.Unlock()
	}()

	for {
		if run.generation != generation {
			return nil, errors.WithStack(errTakenOn())
		}

		if next < len(run.deltas) {
			news := merge(run.deltas[next:])
			next = len(run.deltas)

			s.mu.Unlock()
			for _, delta := range news {
				onDelta(delta)
			}
			s.mu.Lock()

			continue
		}

		if run.done {
			if run.err != nil {
				return nil, run.err
			}

			result := *run.result

			if ctx.Err() == nil {
				run.delivered++
				run.handing++

				var once sync.Once
				result.handed = func(received bool) { once.Do(func() { s.handed(run, received) }) }
			}

			return &result, nil
		}

		changed := run.changed

		s.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			s.mu.Lock()

			return nil, errors.WithStack(ctx.Err())
		}
		s.mu.Lock()
	}
}

// start is called with the mutex held.
func (s *stepRuns) start(ctx context.Context, turnID string, step func(ctx context.Context, onDelta func(Delta)) (*StepResult, error)) *stepRun {
	ctx, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	run := &stepRun{turnID: turnID, cancel: cancel, changed: make(chan struct{})}

	if s.turns == nil {
		s.turns = map[string]*stepRun{}
	}
	s.turns[turnID] = run
	s.all.Add(1)

	go func() {
		defer s.all.Done()
		defer cancel(nil)

		result, err := guarded(ctx, step, func(delta Delta) {
			s.mu.Lock()
			defer s.mu.Unlock()

			run.deltas = append(run.deltas, delta)
			run.notify()
		})

		if err != nil && errors.Is(context.Cause(ctx), errStepStopped) {
			err = errors.WithStack(&TurnError{Code: TurnNotRunning, Message: turnNotRunningMessage})
		}

		s.mu.Lock()
		defer s.mu.Unlock()

		run.done, run.result, run.err = true, result, err
		run.notify()

		if run.followers == 0 {
			s.leave(run)
		}
	}()

	return run
}

// guarded turns a panic of a step into an error: no request is there to
// recover from it, and it would end the server.
func guarded(ctx context.Context, step func(ctx context.Context, onDelta func(Delta)) (*StepResult, error), onDelta func(Delta)) (result *StepResult, err error) {
	defer func() {
		if cause := recover(); cause != nil {
			slog.ErrorContext(ctx, "a step panicked", slog.Any("panic", cause), slog.String("stack", string(debug.Stack())))
			result, err = nil, errors.Errorf("a step panicked: %v", cause)
		}
	}()

	return step(ctx, onDelta)
}

// leave says what becomes of a step nobody follows. The mutex is held.
func (s *stepRuns) leave(run *stepRun) {
	if s.turns[run.turnID] != run {
		return
	}

	if run.timer != nil {
		run.timer.Stop()
		run.timer = nil
	}

	if run.handing > 0 {
		return
	}

	if run.done && (run.delivered > 0 || run.err != nil) {
		delete(s.turns, run.turnID)

		return
	}

	after := StepAbandonAfter
	if run.done {
		// The answer is in the store: only the fact that nobody has it yet
		// is kept.
		run.deltas = nil
		after = StepKeepAfter
	}

	var timer *time.Timer
	timer = time.AfterFunc(after, func() {
		s.mu.Lock()
		defer s.mu.Unlock()

		if run.timer != timer || s.turns[run.turnID] != run {
			return
		}

		delete(s.turns, run.turnID)
		run.cancel(errStepStopped)
	})
	run.timer = timer
}

// takeable tells whether a page that opens may take a turn on: its step is
// under way, or ended with an answer no page received. A turn whose answer was
// received may have a tool under way in the page that is gone: it is not
// taken.
func (s *stepRuns) takeable(turnID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.waiting(turnID) != nil
}

// waiting is called with the mutex held.
func (s *stepRuns) waiting(turnID string) *stepRun {
	run := s.turns[turnID]
	if run == nil || (run.done && (run.delivered > 0 || run.err != nil)) {
		return nil
	}

	return run
}

// take gives a turn to a page that opens. The pages that followed its step
// are let go. False when the turn is not takeable any more.
func (s *stepRuns) take(turnID, holder string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	run := s.waiting(turnID)
	if run == nil {
		return false
	}

	run.takenBy = holder
	run.generation++
	run.notify()

	if run.followers == 0 {
		// The new page has as long as the one before to come for it.
		s.leave(run)
	}

	return true
}

// handed says whether a page got the end it was given. When none did, the
// answer waits for a page again, unless the turn went on since: the page came
// back by another connection, and may have started its calls.
func (s *stepRuns) handed(run *stepRun, received bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	run.handing--
	if !received {
		run.delivered--
	}

	if !run.replaced && run.followers == 0 {
		s.leave(run)
	}
}

// stop ends the step of a turn, if one runs.
func (s *stepRuns) stop(turnID string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if run := s.turns[turnID]; run != nil {
		run.replaced = true
		delete(s.turns, turnID)
		if run.timer != nil {
			run.timer.Stop()
		}
		run.cancel(errStepStopped)
	}
}

// close ends every step and waits for them.
func (s *stepRuns) close() {
	s.mu.Lock()
	s.closed = true
	for turnID, run := range s.turns {
		delete(s.turns, turnID)
		if run.timer != nil {
			run.timer.Stop()
		}
		run.cancel(errStepStopped)
	}
	s.mu.Unlock()

	s.all.Wait()
}

// merge joins the pieces that follow each other, for a page that comes late:
// one piece of text, and the last progress of a call.
func merge(deltas []Delta) []Delta {
	merged := make([]Delta, 0, 4)

	for _, delta := range deltas {
		if len(merged) > 0 {
			last := &merged[len(merged)-1]

			switch {
			case last.kind() != delta.kind():
			case delta.kind() == deltaText || delta.kind() == deltaReasoning:
				last.Content += delta.Content
				last.Reasoning += delta.Reasoning

				continue
			case delta.kind() == deltaTool:
				*last = delta

				continue
			}
		}

		merged = append(merged, delta)
	}

	return merged
}

const (
	deltaOther = iota
	deltaText
	deltaReasoning
	deltaTool
)

func (d Delta) kind() int {
	switch {
	case d.Retry != nil:
		return deltaOther
	case d.Tool != "":
		return deltaTool
	case d.Reasoning != "":
		return deltaReasoning
	case d.Content != "":
		return deltaText
	}

	return deltaOther
}

// StopSteps ends the steps under way, at the end of the server. A turn it
// cuts stays as it was: the page asks its step again.
func (c *Conversations) StopSteps() { c.steps.close() }

// Handed says whether the result reached the page that asked. When it did
// not, the next page that opens may take the turn on. Every caller of Step
// tells it.
func (r *StepResult) Handed(received bool) {
	if r.handed != nil {
		r.handed(received)
	}
}

// StepRequest is what a page says when it asks for a step.
type StepRequest struct {
	WorkspaceID string
	TurnID      string
	// Holder is the page that asks. Empty, it is not checked.
	Holder string
	// After is the number of the last answer of the turn the page has, 0
	// for none. An answer after it was lost on its way: it is given again.
	// Nil, no answer is given twice.
	After *int
}

// replay gives again the answer a page lost, from the store. Nil when the
// page has the last one.
func (c *Conversations) replay(ctx context.Context, turn *model.Turn, messages []model.Message, after int) (*StepResult, error) {
	last := -1
	for i, message := range messages {
		if message.Role == model.RoleAssistant {
			last = i
		}
	}

	if last < 0 || messages[last].Seq <= after {
		return nil, nil
	}

	result := &StepResult{Message: &messages[last], Turn: turn}

	for _, message := range messages[last+1:] {
		if message.Role == model.RoleTool {
			result.Refused = append(result.Refused, message)
		}
	}

	interactions, err := c.Store.ListInteractions(ctx, turn.WorkspaceID)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	for _, interaction := range interactions {
		for _, call := range messages[last].ToolCalls {
			if interaction.TurnID == turn.ID && interaction.ID == resultID(turn.ID, messages[last].Seq, call.ID) {
				result.Interactions = append(result.Interactions, interaction)
			}
		}
	}

	return result, nil
}
