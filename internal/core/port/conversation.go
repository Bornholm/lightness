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
	// returns ErrConflict when the workspace already has an open turn. The
	// uses of the message count from this turn, whatever was reset before.
	CreateTurn(ctx context.Context, turn *model.Turn, first *model.Message) error
	// RewindAndCreateTurn removes the user message at fromSeq and all that
	// follows it (messages, turns, their requests, the compactions that
	// cover them), forgets what the agent read, then opens the turn as
	// CreateTurn does. All of it or nothing. ErrInvalid when fromSeq is not
	// the message of a user, ErrConflict when a turn is open.
	RewindAndCreateTurn(ctx context.Context, turn *model.Turn, first *model.Message, fromSeq int) error
	GetTurn(ctx context.Context, workspaceID, turnID string) (*model.Turn, error)
	// LastTurn returns the most recent turn of a workspace, or ErrNotFound.
	LastTurn(ctx context.Context, workspaceID string) (*model.Turn, error)
	// MoveTurn changes the status of a turn if it is in one of the from
	// statuses. It returns ErrConflict otherwise: somebody else moved it.
	MoveTurn(ctx context.Context, turnID string, from []model.TurnStatus, to model.TurnStatus, reason string, now time.Time) error
	// SetTurnHolder records the page that drives a turn from now on.
	SetTurnHolder(ctx context.Context, turnID, holder string) error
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
	//
	// The interactions the answer asks for are created with it. When one
	// of them is blocking, the turn waits.
	AppendAnswer(ctx context.Context, message *model.Message, afterSeq int, interactions []*model.Interaction) error
	GetMessage(ctx context.Context, id string) (*model.Message, error)
	// GetMessageAt returns the message of a workspace at a sequence
	// number, or ErrNotFound.
	GetMessageAt(ctx context.Context, workspaceID string, seq int) (*model.Message, error)
	// ListMessages returns the messages after a sequence number, in order.
	ListMessages(ctx context.Context, workspaceID string, afterSeq int) ([]model.Message, error)

	SaveCompaction(ctx context.Context, compaction *model.Compaction) error
	// LatestCompaction returns the compaction in force, or ErrNotFound.
	LatestCompaction(ctx context.Context, workspaceID string) (*model.Compaction, error)
	// SaveCommandCompaction records a compaction the user asked for, at
	// once with the check that no turn is open (ErrConflict). A reset
	// covers every message stored at that moment, whatever UpToSeq says,
	// and forgets the reads of the agent.
	SaveCommandCompaction(ctx context.Context, compaction *model.Compaction) error
	// ListCommandCompactions returns the compactions the user asked for,
	// in order.
	ListCommandCompactions(ctx context.Context, workspaceID string) ([]model.Compaction, error)

	// GetAgentState returns the saved state, or an empty one.
	GetAgentState(ctx context.Context, workspaceID string) (*model.AgentState, error)
	SaveAgentState(ctx context.Context, state *model.AgentState) error

	GetInteraction(ctx context.Context, workspaceID, id string) (*model.Interaction, error)
	ListInteractions(ctx context.Context, workspaceID string) ([]model.Interaction, error)
	// CloseInteraction moves a pending interaction to answered or
	// cancelled, records result as the result of its call, and lets the
	// turn run again when nothing else is awaited, with holder as the tab
	// that drives it. It returns ErrConflict when the interaction is no
	// longer pending: nothing is recorded then.
	CloseInteraction(ctx context.Context, interaction *model.Interaction, result *model.Message, holder string) error
	// CancelInteractions closes what a turn that ended still awaited.
	CancelInteractions(ctx context.Context, turnID string, now time.Time) error

	// BeginInvocation writes down that a server tool is about to be
	// called. It returns ErrConflict when the call was begun already.
	BeginInvocation(ctx context.Context, invocation *model.Invocation) error
	GetInvocation(ctx context.Context, id string) (*model.Invocation, error)

	// DeleteConversation removes everything above for a workspace.
	DeleteConversation(ctx context.Context, workspaceID string) error

	// ListSkills returns the latest version of each administered skill.
	ListSkills(ctx context.Context) ([]model.Skill, error)
	// DefinitionsDisabled returns the keys of the definitions of a kind
	// that came from the directory of definitions and are turned off.
	DefinitionsDisabled(ctx context.Context, kind model.DefinitionKind) (map[string]bool, error)
	GetSkill(ctx context.Context, key string, version int) (*model.Skill, error)
	// PublishSkill stores a new version, with the next number.
	PublishSkill(ctx context.Context, skill *model.Skill) error
	DeleteSkill(ctx context.Context, key string) error
	// ListChatCommands returns the commands of the conversation of the
	// directory of definitions.
	ListChatCommands(ctx context.Context) ([]model.ChatCommand, error)
	// PublishChatCommand creates or replaces a command.
	PublishChatCommand(ctx context.Context, command *model.ChatCommand) error
	DeleteChatCommand(ctx context.Context, key string) error
}
