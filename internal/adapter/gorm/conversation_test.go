package gorm

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
)

// The answer of a step is recorded once, and only while its turn runs: a
// second step sent at the same time, or an answer that comes back after a
// stop, is refused instead of being appended.
func TestAppendAnswer_OnlyOnceAndOnlyWhileRunning(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	now := time.Now()

	workspace := &model.Workspace{ID: "w1", OwnerID: "u1", Name: "Ventes", StorageID: "s1", Status: model.WorkspaceActive}
	if err := store.CreateWorkspace(ctx, workspace); err != nil {
		t.Fatalf("%+v", err)
	}

	turn := &model.Turn{ID: "t1", WorkspaceID: "w1", Status: model.TurnRunning, StartedAt: now}
	first := &model.Message{WorkspaceID: "w1", TurnID: "t1", Role: model.RoleUser, Content: "bonjour", CreatedAt: now}

	if err := store.CreateTurn(ctx, turn, first); err != nil {
		t.Fatalf("%+v", err)
	}

	second := &model.Turn{ID: "t2", WorkspaceID: "w1", Status: model.TurnRunning, StartedAt: now}
	if err := store.CreateTurn(ctx, second, &model.Message{WorkspaceID: "w1", TurnID: "t2", Role: model.RoleUser}); !errors.Is(err, port.ErrConflict) {
		t.Fatalf("a second open turn: expected a conflict, got %v", err)
	}

	answer := func() *model.Message {
		return &model.Message{WorkspaceID: "w1", TurnID: "t1", Role: model.RoleAssistant, Content: "salut", CreatedAt: now}
	}

	if err := store.AppendAnswer(ctx, answer(), first.Seq, nil); err != nil {
		t.Fatalf("%+v", err)
	}

	// The second step read the same history as the first.
	if err := store.AppendAnswer(ctx, answer(), first.Seq, nil); !errors.Is(err, port.ErrConflict) {
		t.Errorf("a second answer to the same step: expected a conflict, got %v", err)
	}

	if err := store.MoveTurn(ctx, "t1", []model.TurnStatus{model.TurnRunning}, model.TurnInterrupted, "", now); err != nil {
		t.Fatalf("%+v", err)
	}

	if err := store.AppendAnswer(ctx, answer(), first.Seq+1, nil); !errors.Is(err, port.ErrConflict) {
		t.Errorf("an answer after the stop: expected a conflict, got %v", err)
	}

	messages, err := store.ListMessages(ctx, "w1", 0)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if len(messages) != 2 {
		t.Errorf("expected the question and one answer, got %d messages", len(messages))
	}
}
