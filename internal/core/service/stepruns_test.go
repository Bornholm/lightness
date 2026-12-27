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
		result, err := runs.follow(t.Context(), "t", step, func(Delta) {})
		if err != nil {
			t.Fatalf("%+v", err)
		}

		return result
	}

	dead := ask()
	ask().Handed(true)
	dead.Handed(false)

	if runs.take("t") || len(runs.turns) != 0 {
		t.Errorf("an answer the page has waits for another page")
	}

	// Alone, the failure keeps the answer, once.
	lost := ask()
	lost.Handed(false)
	lost.Handed(false)

	if !runs.take("t") {
		t.Error("the answer nobody got is forgotten")
	}

	// A stop forgets it for good, and a failure that comes after does not
	// bring it back.
	stopped := ask()
	runs.stop("t")
	stopped.Handed(false)

	if runs.take("t") || len(runs.turns) != 0 {
		t.Error("a stopped step waits for a page")
	}

	runs.close()
}
