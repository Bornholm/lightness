package model

import (
	"encoding/json"
	"time"
)

// Capabilities an extension may ask for. A contribution or a call of the
// mediated API is refused when the capability it needs was not approved.
const (
	CapabilityTools        = "tools"
	CapabilityInteractions = "interactions"
	CapabilityCompaction   = "compaction"
	CapabilityPanels       = "panels"
	CapabilityMenus        = "menus"
	CapabilityActions      = "actions"
	CapabilityRenderers    = "renderers"
	CapabilityFilesRead    = "files.read"
	CapabilityFilesWrite   = "files.write"
	CapabilityConversation = "conversation.read"
	// CapabilityViewers lets an extension show the files of some suffixes
	// in the editor.
	CapabilityViewers = "viewers"
	// CapabilityPreview lets an extension ask for an address where the
	// server serves the published files of the workspace.
	CapabilityPreview = "preview"
	// CapabilityRender lets an extension have the server take a screenshot
	// of a published page of the workspace, or print it to PDF.
	CapabilityRender = "render"
	// CapabilityContext lets an extension add text to the instructions of
	// the agent: its own, and files of the workspace.
	CapabilityContext = "context"
	// CapabilityCollections lets an extension read the collections of
	// files the instance holds and the role of the person may use.
	CapabilityCollections = "collections.read"
	// CapabilityCommands lets an extension answer commands of the
	// conversation, typed after "/".
	CapabilityCommands = "commands"
)

// Capabilities lists every capability the kernel knows, in the order the
// administration shows them.
var Capabilities = []string{
	CapabilityTools, CapabilityInteractions, CapabilityCompaction, CapabilityPanels, CapabilityMenus,
	CapabilityActions, CapabilityRenderers, CapabilityFilesRead, CapabilityFilesWrite, CapabilityConversation,
	CapabilityViewers, CapabilityPreview, CapabilityContext, CapabilityCollections, CapabilityCommands,
	CapabilityRender,
}

// ExtensionSDK is the version of the mediated API the kernel speaks.
const ExtensionSDK = "1"

// Kinds of tools an extension contributes.
const (
	// ExtensionToolLocal runs in the frame of the extension.
	ExtensionToolLocal = "local"
	// ExtensionToolInteraction shows a request in the conversation. The
	// kernel stores it; the extension only renders it.
	ExtensionToolInteraction = "interaction"
)

// ExtensionTool is a tool contributed by an extension.
type ExtensionTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
	Kind        string         `json:"kind"`
	// Blocking makes the turn wait for the answer of an interaction.
	Blocking bool `json:"blocking,omitempty"`
	// ResponseSchema is what an answer must match. A value of the form
	// {"$args": "/choices/*/id"} is replaced by the values found at that
	// place in the arguments of the call, so an answer can be bound to
	// what was asked.
	ResponseSchema map[string]any `json:"response_schema,omitempty"`
	// ResponseSchemaFrom names the argument that holds the schema of the
	// answer, for a tool whose question is itself a schema.
	ResponseSchemaFrom string `json:"response_schema_from,omitempty"`
}

// ExtensionSlot is a place of the interface an extension fills.
// ExtensionCommand is a command of the conversation an extension answers.
type ExtensionCommand struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// Hint says what to type after the name.
	Hint string `json:"hint,omitempty"`
}

type ExtensionSlot struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// Slot names the place: a panel, a menu, the action bar.
	Slot string `json:"slot,omitempty"`
	// Exclusive means one extension only may fill the slot: the highest
	// priority wins.
	Exclusive bool `json:"exclusive,omitempty"`
}

// ExtensionRenderer replaces how the result of a tool, or a kind of message,
// is shown.
type ExtensionRenderer struct {
	Tool string `json:"tool,omitempty"`
	Role string `json:"role,omitempty"`
}

// ExtensionViewer shows, in the editor, the files whose name ends with one
// of its suffixes.
type ExtensionViewer struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// Suffixes are lower case and start with a dot: ".pdf". They are
	// compared without regard to case.
	Suffixes []string `json:"suffixes"`
}

// ExtensionContributions is what an extension adds to the application.
type ExtensionContributions struct {
	Tools      []ExtensionTool     `json:"tools,omitempty"`
	Panels     []ExtensionSlot     `json:"panels,omitempty"`
	Menus      []ExtensionSlot     `json:"menus,omitempty"`
	Actions    []ExtensionSlot     `json:"actions,omitempty"`
	Renderers  []ExtensionRenderer `json:"renderers,omitempty"`
	Compaction bool                `json:"compaction,omitempty"`
	Viewers    []ExtensionViewer   `json:"viewers,omitempty"`
	// Commands are commands of the conversation the extension answers in
	// its hidden frame.
	Commands []ExtensionCommand `json:"commands,omitempty"`
	// Instructions is fixed text added to the instructions of the agent.
	Instructions string `json:"instructions,omitempty"`
	// ContextFiles are workspace paths whose published content is added to
	// the instructions of the agent.
	ContextFiles []string `json:"context_files,omitempty"`
}

// ExtensionManifest is the manifest.json of a package.
type ExtensionManifest struct {
	ID            string                 `json:"id"`
	Name          string                 `json:"name"`
	Description   string                 `json:"description,omitempty"`
	Version       string                 `json:"version"`
	SDK           string                 `json:"sdk"`
	Entry         string                 `json:"entry"`
	Capabilities  []string               `json:"capabilities"`
	Contributions ExtensionContributions `json:"contributions"`
}

// ExtensionStatus is where an installed extension stands.
type ExtensionStatus string

const (
	// ExtensionPending waits for the administrator to approve the
	// capabilities it asks for.
	ExtensionPending  ExtensionStatus = "pending"
	ExtensionApproved ExtensionStatus = "approved"
	ExtensionDisabled ExtensionStatus = "disabled"
)

// Extension is the installed version of a Web extension. Which roles may
// use it is a matter of policy, like any other resource.
type Extension struct {
	ID      string `gorm:"primaryKey"`
	Version string `gorm:"not null"`
	// SHA256 is the digest of the package as it was uploaded.
	SHA256   string            `gorm:"not null"`
	Manifest ExtensionManifest `gorm:"serializer:json"`
	// Approved holds the capabilities the administrator agreed to. A
	// version that asks for more goes back to pending.
	Approved []string        `gorm:"serializer:json"`
	Status   ExtensionStatus `gorm:"not null"`
	// Priority decides who fills an exclusive slot: the highest wins.
	Priority    int
	InstalledAt time.Time
	ApprovedAt  *time.Time
}

// ExtensionFile is one file of an installed package.
type ExtensionFile struct {
	ExtensionID string `gorm:"primaryKey"`
	Path        string `gorm:"primaryKey"`
	Data        []byte
}

// InteractionStatus is where a request shown in the conversation stands.
type InteractionStatus string

const (
	InteractionPending   InteractionStatus = "pending"
	InteractionAnswered  InteractionStatus = "answered"
	InteractionCancelled InteractionStatus = "cancelled"
	// InteractionShown is the state of a request that expects no answer.
	InteractionShown InteractionStatus = "shown"
)

// Interaction is a structured request an extension shows in the
// conversation: a question, a form, a diagram. The kernel owns it. The
// extension that renders it may be missing, and the request still stands.
type Interaction struct {
	// ID is the identifier of the result of the call that asked: there is
	// one interaction per call.
	ID          string `gorm:"primaryKey"`
	WorkspaceID string `gorm:"index;not null"`
	TurnID      string `gorm:"index;not null"`
	CallID      string `gorm:"not null"`
	// OwnerID is the user who may answer.
	OwnerID string `gorm:"not null"`
	// Extension, Tool and RendererVersion say what was meant to render the
	// request, and in which version.
	Extension       string
	Tool            string
	RendererVersion string
	Blocking        bool
	// Request is the arguments of the call, and Schema what an answer
	// must match.
	Request   json.RawMessage   `gorm:"type:text"`
	Schema    json.RawMessage   `gorm:"type:text"`
	Response  json.RawMessage   `gorm:"type:text"`
	Status    InteractionStatus `gorm:"index;not null"`
	CreatedAt time.Time
	ClosedAt  *time.Time
}
