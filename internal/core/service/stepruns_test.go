package service

import (
	"context"
	"testing"
)

// The write to a dead connection fails after the page got its answer by
// another one: the answer does not wait for a page again, since its calls may
// have started.
func TestStepRuns_LateFailureOfADeadConnection(t *testing.T) {
	var runs stepRuns
	step := func(context.Context, func(Delta)) (*StepResult, error) { return &StepResult{}, nil }

	ask := func() *StepResult {
		result, err := runs.follow(t.Context(), "t", "tab", step, func(Delta) {})
		if err != nil {
			t.Fatalf("%+v", err)
		}

		return result
	}

	dead := ask()
	ask().Handed(true)
	dead.Handed(false)

	if runs.takeable("t") || len(runs.turns) != 0 {
		t.Errorf("an answer the page has waits for another page")
	}

	// Alone, the failure keeps the answer, once.
	lost := ask()
	lost.Handed(false)
	lost.Handed(false)

	if !runs.takeable("t") {
		t.Error("the answer nobody got is forgotten")
	}

	// A stop forgets it for good, and a failure that comes after does not
	// bring it back.
	stopped := ask()
	runs.stop("t")
	stopped.Handed(false)

	if runs.takeable("t") || len(runs.turns) != 0 {
		t.Error("a stopped step waits for a page")
	}

	runs.close()
}

// The page of before asks again before the store knows that another one took
// the turn on: it is refused all the same.
func TestStepRuns_OldPageRefusedAtOnce(t *testing.T) {
	var runs stepRuns
	defer runs.close()

	step := func(context.Context, func(Delta)) (*StepResult, error) { return &StepResult{}, nil }
	ask := func(holder string) error {
		result, err := runs.follow(t.Context(), "t", holder, step, func(Delta) {})
		if err == nil {
			result.Handed(false)
		}

		return err
	}

	if err := ask("old"); err != nil || !runs.take("t", "new") {
		t.Fatalf("the turn was not taken on: %+v", err)
	}

	for range 2 {
		if err := ask("old"); err == nil {
			t.Error("the page of before follows the step")
		}
		if err := ask("new"); err != nil {
			t.Errorf("the new page is refused: %+v", err)
		}
	}
}
