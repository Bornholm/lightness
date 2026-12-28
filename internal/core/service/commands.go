package service

import (
	"context"
	"time"

	"github.com/bornholm/lightness/internal/core/chat"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

// Mark is where the user reset or compacted the conversation: the
// conversation shows it after the message AfterSeq.
type Mark struct {
	AfterSeq int       `json:"after_seq"`
	Kind     string    `json:"kind"`
	At       time.Time `json:"at"`
}

// Kinds of mark.
const (
	MarkReset   = "reset"
	MarkCompact = "compact"
)

func toMark(compaction model.Compaction) Mark {
	kind := MarkCompact
	if compaction.Strategy == model.CompactionReset {
		kind = MarkReset
	}

	return Mark{AfterSeq: compaction.UpToSeq, Kind: kind, At: compaction.CreatedAt}
}

// idle refuses a command while a turn is open: the command would change
// what that turn relies on.
func (c *Conversations) idle(ctx context.Context, workspaceID string) error {
	turn, err := c.Store.LastTurn(ctx, workspaceID)
	if errors.Is(err, port.ErrNotFound) {
		return nil
	}

	if err != nil {
		return errors.WithStack(err)
	}

	if turn.Status.Open() {
		return errors.WithStack(&TurnError{Code: TurnInProgress, Message: "Un tour est en cours : attendez sa fin ou arrêtez-le."})
	}

	return nil
}

// since returns what the agent still sees: the summary in force and the
// messages after it.
func (c *Conversations) since(ctx context.Context, workspaceID string) (string, []model.Message, error) {
	previous, after := "", 0

	compaction, err := c.Store.LatestCompaction(ctx, workspaceID)
	if err == nil {
		previous, after = compaction.Summary, compaction.UpToSeq
	} else if !errors.Is(err, port.ErrNotFound) {
		return "", nil, errors.WithStack(err)
	}

	messages, err := c.Store.ListMessages(ctx, workspaceID, after)
	if err != nil {
		return "", nil, errors.WithStack(err)
	}

	return previous, messages, nil
}

// Reset makes the agent forget the conversation so far. The messages stay
// stored and shown; the agent no longer sees them, nor the versions of the
// files it read.
func (c *Conversations) Reset(ctx context.Context, principal *Principal, workspaceID string) (*Mark, error) {
	workspace, err := c.Workspaces.Get(ctx, principal, workspaceID)
	if err != nil {
		return nil, err
	}

	if err := c.idle(ctx, workspace.ID); err != nil {
		return nil, err
	}

	previous, messages, err := c.since(ctx, workspace.ID)
	if err != nil {
		return nil, err
	}

	// A command of a plugin may have worked on objects for a message that was
	// never sent.
	uses, err := c.Objects.uses(ctx, workspace.ID)
	if err != nil {
		return nil, err
	}

	if len(messages) == 0 && previous == "" && len(uses) == 0 {
		return nil, errors.WithStack(&TurnError{Code: NothingToDo, Message: "L'agent n'a rien à oublier : la conversation est déjà vide."})
	}

	// The store covers every message stored when it writes, and forgets
	// what the agent read, in one transaction.
	compaction := &model.Compaction{WorkspaceID: workspace.ID, Strategy: model.CompactionReset, CreatedAt: c.now()}
	if err := c.saveCommandCompaction(ctx, compaction); err != nil {
		return nil, err
	}

	mark := toMark(*compaction)

	return &mark, nil
}

// Compact replaces, in what the agent sees, the whole conversation so far by
// a summary the model of the workspace writes.
func (c *Conversations) Compact(ctx context.Context, principal *Principal, workspaceID string) (*Mark, error) {
	workspace, err := c.Workspaces.Get(ctx, principal, workspaceID)
	if err != nil {
		return nil, err
	}

	if err := c.idle(ctx, workspace.ID); err != nil {
		return nil, err
	}

	if workspace.ModelID == "" {
		return nil, errors.WithStack(&TurnError{Code: ModelRequired, Message: "Choisissez un modèle : c'est lui qui écrit le résumé."})
	}

	resolved, err := c.resolve(ctx, principal, workspace, workspace.ModelID)
	if err != nil {
		return nil, err
	}

	previous, messages, err := c.since(ctx, workspace.ID)
	if err != nil {
		return nil, err
	}

	if len(messages) == 0 {
		return nil, errors.WithStack(&TurnError{Code: NothingToDo, Message: "Rien à résumer : aucun message depuis le dernier résumé."})
	}

	older := make([]chat.Message, 0, len(messages))
	for _, message := range messages {
		older = append(older, toChat(message))
	}

	plan := contextPlan{budget: resolved.Model.ContextWindow - resolved.Model.MaxOutputTokens}

	summary, strategy := c.summarize(ctx, SummaryRequest{
		Principal: principal, Workspace: workspace, Previous: previous, Messages: older,
		MaxTokens: plan.maxSummaryTokens(), Resolved: resolved,
	})
	if strategy == model.CompactionTruncated {
		return nil, errors.WithStack(&TurnError{Code: InvalidSummary, Message: "Le modèle n'a pas pu écrire le résumé. Rien n'a changé : réessayez, ou utilisez /reset."})
	}

	compaction := &model.Compaction{
		WorkspaceID: workspace.ID, UpToSeq: messages[len(messages)-1].Seq, Summary: summary,
		Strategy: strategy, CreatedAt: c.now(),
	}
	if err := c.saveCommandCompaction(ctx, compaction); err != nil {
		return nil, err
	}

	mark := toMark(*compaction)

	return &mark, nil
}

// saveCommandCompaction records a compaction of /reset or /compact, refused
// if a turn opened meanwhile.
func (c *Conversations) saveCommandCompaction(ctx context.Context, compaction *model.Compaction) error {
	err := c.Store.SaveCommandCompaction(ctx, compaction)
	if errors.Is(err, port.ErrConflict) {
		return errors.WithStack(&TurnError{Code: TurnInProgress, Message: "Un tour est en cours : attendez sa fin ou arrêtez-le."})
	}

	return errors.WithStack(err)
}

// marks returns where the user reset or compacted the conversation.
func (c *Conversations) marks(ctx context.Context, workspaceID string) ([]Mark, error) {
	compactions, err := c.Store.ListCommandCompactions(ctx, workspaceID)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	marks := make([]Mark, 0, len(compactions))
	for _, compaction := range compactions {
		marks = append(marks, toMark(compaction))
	}

	return marks, nil
}
