package model

import (
	"strings"
	"time"
)

// TurnStatus is where a turn stands.
type TurnStatus string

const (
	TurnRunning            TurnStatus = "running"
	TurnWaitingInteraction TurnStatus = "waiting_interaction"
	TurnInterrupted        TurnStatus = "interrupted"
	TurnFailed             TurnStatus = "failed"
	TurnDone               TurnStatus = "done"
)

// Open tells whether the turn still expects something.
func (s TurnStatus) Open() bool {
	return s == TurnRunning || s == TurnWaitingInteraction
}

// Turn is one request of the user and everything the agent did to answer
// it. A workspace has at most one open turn.
type Turn struct {
	ID          string `gorm:"primaryKey"`
	WorkspaceID string `gorm:"index;not null"`
	Number      int
	Status      TurnStatus `gorm:"index;not null"`
	// ModelID and ProviderID are what the turn really used. A change of
	// model applies to the next turn.
	ModelID    string
	ProviderID string
	// Holder is the tab that drives the turn.
	Holder string
	// Error explains a failed turn to the user.
	Error string
	// CompactionID is the compaction the last step of the turn relied on.
	CompactionID string
	StartedAt    time.Time
	EndedAt      *time.Time
}

// ToolSide tells where a tool runs.
type ToolSide string

const (
	// ToolLocal runs in the browser, in the workspace sandbox.
	ToolLocal ToolSide = "local"
	// ToolServer runs on the server.
	ToolServer ToolSide = "server"
	// ToolInteraction is a request shown in the conversation. The server
	// records it when the model asks, and its answer is the result.
	ToolInteraction ToolSide = "interaction"
)

// ToolCallRecord is a call the model asked for, as it was stored.
type ToolCallRecord struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Arguments string   `json:"arguments"`
	Side      ToolSide `json:"side"`
	// Extension is the Web extension that contributed the tool, if any.
	Extension string `json:"extension,omitempty"`
}

// ToolStatus is the outcome of a tool call.
type ToolStatus string

const (
	ToolOK          ToolStatus = "ok"
	ToolError       ToolStatus = "error"
	ToolRefused     ToolStatus = "refused"
	ToolInterrupted ToolStatus = "interrupted"
	// ToolUnknown means an external effect may or may not have happened.
	ToolUnknown ToolStatus = "unknown"
)

// Roles of stored messages.
const (
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
)

// Message is one entry of the conversation of a workspace. Messages are
// ordered by Seq and never change once written.
type Message struct {
	ID          string `gorm:"primaryKey"`
	WorkspaceID string `gorm:"uniqueIndex:idx_messages_order;not null"`
	Seq         int    `gorm:"uniqueIndex:idx_messages_order;not null"`
	TurnID      string `gorm:"index"`
	Role        string `gorm:"not null"`
	Content     string
	// Command is what the user typed, "/name arguments", when the
	// message is a command: Content is then the text it became.
	Command string
	// ToolCalls is set on assistant messages.
	ToolCalls []ToolCallRecord `gorm:"serializer:json"`
	// ToolCallID, ToolName and ToolStatus are set on tool messages.
	ToolCallID string
	ToolName   string
	ToolStatus ToolStatus
	// Images are the pictures of the workspace a tool result shows, such
	// as a screenshot: the model sees them when it accepts images.
	Images           []ImageRef `gorm:"serializer:json"`
	PromptTokens     int64
	CompletionTokens int64
	CreatedAt        time.Time
	// Uses are the objects of the plugins the text may come from. Creating a
	// turn stores them apart from the message, and nothing reads them back.
	Uses []ObjectUse `gorm:"-"`
}

// ImageRef is a picture of the workspace, by its path and the digest of the
// version a message shows.
type ImageRef struct {
	Path      string `json:"path"`
	SHA256    string `json:"sha256"`
	MediaType string `json:"media_type"`
	Size      int64  `json:"size,omitempty"`
}

// Limits of the images of a tool result.
const (
	MaxResultImages     = 4
	MaxResultImageBytes = 5 << 20
)

// ImageMediaType is the type of a picture a model reads, by the suffix of
// its path, or "" for another file.
func ImageMediaType(path string) string {
	lower := strings.ToLower(path)

	switch {
	case strings.HasSuffix(lower, ".png"):
		return "image/png"
	case strings.HasSuffix(lower, ".jpg"), strings.HasSuffix(lower, ".jpeg"):
		return "image/jpeg"
	case strings.HasSuffix(lower, ".webp"):
		return "image/webp"
	}

	return ""
}

// Invocation records that a server tool was called, before the call starts.
// A call that left no result can then be told from one that never ran.
type Invocation struct {
	// ID is the identifier of the result of the call.
	ID          string `gorm:"primaryKey"`
	WorkspaceID string `gorm:"index;not null"`
	TurnID      string `gorm:"index"`
	Tool        string
	// External is true when the tool may act outside the instance.
	External  bool
	StartedAt time.Time
}

// Compaction strategies.
const (
	CompactionNative    = "native"
	CompactionTruncated = "truncated"
	CompactionExtension = "extension"
	// CompactionReset forgets everything up to UpToSeq: its summary is
	// empty.
	CompactionReset = "reset"
)

// Compaction replaces, in what is sent to the model, every message up to
// UpToSeq by a summary. The messages themselves stay stored.
type Compaction struct {
	ID          string `gorm:"primaryKey"`
	WorkspaceID string `gorm:"index;not null"`
	UpToSeq     int
	Summary     string
	Strategy    string
	// Command is true when the user asked for it, with /reset or
	// /compact: the conversation shows where it took place.
	Command   bool `gorm:"not null;default:false"`
	CreatedAt time.Time
}

// AgentState is what the agent's sandbox knows beyond the files: the
// versions it has read, and its working directory. It is structured data,
// saved on its own, that no summary of the conversation can alter.
type AgentState struct {
	WorkspaceID string            `gorm:"primaryKey"`
	Reads       map[string]string `gorm:"serializer:json"`
	Dir         string
	UpdatedAt   time.Time
}

// ChatCommand is a command of the conversation the directory of definitions
// holds: its content, with the arguments in place of $ARGUMENTS, is the
// message the agent receives.
type ChatCommand struct {
	Key          string `gorm:"primaryKey"`
	Description  string
	ArgumentHint string
	Content      string
	PublishedAt  time.Time
}

// Skill is one immutable version of an administered skill.
type Skill struct {
	Key         string `gorm:"primaryKey"`
	Version     int    `gorm:"primaryKey;autoIncrement:false"`
	Name        string `gorm:"not null"`
	Description string
	Content     string
	PublishedAt time.Time
}
