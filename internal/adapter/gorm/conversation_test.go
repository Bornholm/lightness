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

// A database of an earlier version has compactions without the column
// Command: once migrated, they read as automatic ones.
func TestMigrate_CompactionsWithoutCommand(t *testing.T) {
	path := t.TempDir() + "/old.sqlite"

	store, err := Open(path)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	ctx := context.Background()

	// The table as an earlier version left it, with one compaction.
	if err := store.db.Exec("ALTER TABLE compactions DROP COLUMN command").Error; err != nil {
		t.Fatalf("%+v", err)
	}

	if err := store.db.Exec("INSERT INTO compactions (id, workspace_id, up_to_seq, summary, strategy, created_at) VALUES ('c1', 'w1', 4, 'résumé', 'native', ?)", time.Now()).Error; err != nil {
		t.Fatalf("%+v", err)
	}

	if err := store.migrate(); err != nil {
		t.Fatalf("%+v", err)
	}

	latest, err := store.LatestCompaction(ctx, "w1")
	if err != nil || latest.Command || latest.Summary != "résumé" {
		t.Fatalf("the old compaction after the migration: %+v %v", latest, err)
	}

	if listed, err := store.ListCommandCompactions(ctx, "w1"); err != nil || len(listed) != 0 {
		t.Errorf("an automatic compaction is listed as a command: %+v %v", listed, err)
	}
}

// /reset covers every message stored when it is written, and is refused
// while a turn is open.
func TestSaveCommandCompaction(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	now := time.Now()

	if err := store.CreateWorkspace(ctx, &model.Workspace{ID: "w1", OwnerID: "u1", Name: "Ventes", StorageID: "s1", Status: model.WorkspaceActive}); err != nil {
		t.Fatalf("%+v", err)
	}

	if err := store.SaveAgentState(ctx, &model.AgentState{WorkspaceID: "w1", Reads: map[string]string{"/home/user/a": "x"}, Dir: "/home/user/d"}); err != nil {
		t.Fatalf("%+v", err)
	}

	turn := &model.Turn{ID: "t1", WorkspaceID: "w1", Status: model.TurnRunning, StartedAt: now}
	if err := store.CreateTurn(ctx, turn, &model.Message{WorkspaceID: "w1", TurnID: "t1", Role: model.RoleUser, Content: "bonjour", CreatedAt: now}); err != nil {
		t.Fatalf("%+v", err)
	}

	reset := &model.Compaction{WorkspaceID: "w1", Strategy: model.CompactionReset, CreatedAt: now}
	if err := store.SaveCommandCompaction(ctx, reset); !errors.Is(err, port.ErrConflict) {
		t.Fatalf("a reset during a turn: %v", err)
	}

	if err := store.MoveTurn(ctx, "t1", []model.TurnStatus{model.TurnRunning}, model.TurnDone, "", now); err != nil {
		t.Fatalf("%+v", err)
	}

	if err := store.SaveCommandCompaction(ctx, reset); err != nil || reset.UpToSeq != 1 || !reset.Command {
		t.Fatalf("the reset: %+v %v", reset, err)
	}

	state, err := store.GetAgentState(ctx, "w1")
	if err != nil || len(state.Reads) != 0 || state.Dir != "/home/user/d" {
		t.Errorf("the agent state after the reset: %+v %v", state, err)
	}
}
