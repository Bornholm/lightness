package port

import (
	"context"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
)

// ConversationStore persists turns, messages, compactions, the agent state
// and the administered skills.
type ConversationStore interface {
	// CreateTurn opens a turn with its first message, numbering both. It
	// returns ErrConflict when the workspace already has an open turn.
	CreateTurn(ctx context.Context, turn *model.Turn, first *model.Message) error
	GetTurn(ctx context.Context, workspaceID, turnID string) (*model.Turn, error)
	// LastTurn returns the most recent turn of a workspace, or ErrNotFound.
	LastTurn(ctx context.Context, workspaceID string) (*model.Turn, error)
	// MoveTurn changes the status of a turn if it is in one of the from
	// statuses. It returns ErrConflict otherwise: somebody else moved it.
	MoveTurn(ctx context.Context, turnID string, from []model.TurnStatus, to model.TurnStatus, reason string, now time.Time) error
	// SetTurnCompaction records the compaction a step relied on.
	SetTurnCompaction(ctx context.Context, turnID, compactionID string) error

	// AppendMessage gives the message the next sequence number of its
	// workspace. It returns ErrConflict when a message with this
	// identifier exists: the caller reads it instead.
	AppendMessage(ctx context.Context, message *model.Message) error
	// AppendAnswer appends the answer of a step, if and only if its turn
	// is still running and nothing was appended to the workspace after
	// afterSeq. It returns ErrConflict otherwise: the turn was stopped, or
	// another step answered first.
	AppendAnswer(ctx context.Context, message *model.Message, afterSeq int) error
	GetMessage(ctx context.Context, id string) (*model.Message, error)
	// ListMessages returns the messages after a sequence number, in order.
	ListMessages(ctx context.Context, workspaceID string, afterSeq int) ([]model.Message, error)

	SaveCompaction(ctx context.Context, compaction *model.Compaction) error
	// LatestCompaction returns the compaction in force, or ErrNotFound.
	LatestCompaction(ctx context.Context, workspaceID string) (*model.Compaction, error)

	// GetAgentState returns the saved state, or an empty one.
	GetAgentState(ctx context.Context, workspaceID string) (*model.AgentState, error)
	SaveAgentState(ctx context.Context, state *model.AgentState) error

	// DeleteConversation removes everything above for a workspace.
	DeleteConversation(ctx context.Context, workspaceID string) error

	// ListSkills returns the latest version of each administered skill.
	ListSkills(ctx context.Context) ([]model.Skill, error)
	GetSkill(ctx context.Context, key string, version int) (*model.Skill, error)
	// PublishSkill stores a new version, with the next number.
	PublishSkill(ctx context.Context, skill *model.Skill) error
	DeleteSkill(ctx context.Context, key string) error
}
