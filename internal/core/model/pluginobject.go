package model

import "time"

// PluginObject is an object of a type a plugin declares, such as a collection
// of documents. lightness keeps it and does not know what it means.
type PluginObject struct {
	ID string `gorm:"primaryKey"`
	// PluginID and Type name the type: they never change.
	PluginID string `gorm:"index:idx_plugin_object_kind;not null"`
	Type     string `gorm:"index:idx_plugin_object_kind;not null"`
	// OwnerID is the user a personal object belongs to, empty for an object
	// of the instance.
	OwnerID string `gorm:"index;not null;default:''"`
	Name    string `gorm:"not null"`
	// Values is a JSON object, as the type described it when it was saved. A
	// later version of the plugin may not accept it any more.
	Values string `gorm:"not null"`
	// Models are the only models that may read the object, empty for all of
	// them. A list with no usable model left still bars the others.
	Models    []string `gorm:"serializer:json"`
	Enabled   bool
	CreatedAt time.Time
	UpdatedAt time.Time
}

// ObjectUse records that a tool of the conversation of a workspace worked on an
// object: what it returned may be in what the model reads, until a reset.
type ObjectUse struct {
	WorkspaceID string `gorm:"primaryKey"`
	ObjectID    string `gorm:"primaryKey"`
	// Name and Models are those of the object at its last use, then those it
	// had when it was deleted. They count from there.
	Name   string
	Models []string `gorm:"serializer:json"`
	UsedAt time.Time
}

// PluginObjectState is what the last job said of an object, and what somebody
// answered. It lives apart from the object: saving one never undoes the other.
type PluginObjectState struct {
	ObjectID string `gorm:"primaryKey"`
	// State is ready, working, warning or error.
	State    string
	Message  string
	Counters []PluginCounter `gorm:"serializer:json"`
	// ConfirmKey names what the plugin asks to confirm, empty for nothing,
	// and ConfirmMessage says it. Confirmed is the key
	// accepted, until a report no longer asks for it.
	ConfirmKey     string
	ConfirmMessage string
	Confirmed      string
	ReportedAt     time.Time
}

// Waiting tells whether the plugin waits for a confirmation.
func (s PluginObjectState) Waiting() bool {
	return s.ConfirmKey != "" && s.ConfirmKey != s.Confirmed
}

// PluginCounter is a number a plugin shows about an object.
type PluginCounter struct {
	Label string `json:"label"`
	Value int64  `json:"value"`
	Bytes bool   `json:"bytes,omitempty"`
}

// PluginJobOutcome is how the last run of a job ended.
type PluginJobOutcome string

const (
	// PluginJobRunning is also the state of a run a restart cut short.
	PluginJobRunning PluginJobOutcome = "running"
	PluginJobDone    PluginJobOutcome = "done"
	PluginJobFailed  PluginJobOutcome = "failed"
	// PluginJobReplaced is a run stopped because an object changed: another
	// one follows.
	PluginJobReplaced PluginJobOutcome = "replaced"
)

// PluginJob is the last run of the job of a plugin.
type PluginJob struct {
	PluginID  string `gorm:"primaryKey"`
	StartedAt time.Time
	// EndedAt is zero while the run goes on.
	EndedAt time.Time
	Outcome PluginJobOutcome
	// Message says why it failed.
	Message string
	// Objects is how many objects it was given.
	Objects int
}
