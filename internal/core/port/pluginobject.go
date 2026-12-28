package port

import (
	"context"

	"github.com/bornholm/lightness/internal/core/model"
)

// PluginObjectStore persists the objects of the plugins and what their jobs
// say of them.
type PluginObjectStore interface {
	// ListPluginObjects returns the objects of a plugin, of the instance and
	// of the users, sorted by name.
	ListPluginObjects(ctx context.Context, pluginID string) ([]model.PluginObject, error)
	// ListAllPluginObjects returns the objects of every plugin, removed ones
	// included.
	ListAllPluginObjects(ctx context.Context) ([]model.PluginObject, error)
	GetPluginObject(ctx context.Context, id string) (*model.PluginObject, error)
	// GetPluginObjects returns the objects of ids that exist, by id.
	GetPluginObjects(ctx context.Context, ids []string) (map[string]model.PluginObject, error)
	SavePluginObject(ctx context.Context, object *model.PluginObject) error
	// CreateUserPluginObject creates an object of a user, or returns
	// ErrLimitReached when they have limit of them for the plugin.
	CreateUserPluginObject(ctx context.Context, object *model.PluginObject, limit int) error
	// OwnsPluginObjects tells whether a user has objects of a type.
	OwnsPluginObjects(ctx context.Context, pluginID, objectType, ownerID string) (bool, error)
	// DeletePluginObject removes an object with its state. The conversations
	// that used it keep its name and its models.
	DeletePluginObject(ctx context.Context, id string) error

	// PluginObjectStates returns the states of the objects of a plugin, by
	// object. An object no job reported on has none.
	PluginObjectStates(ctx context.Context, pluginID string) (map[string]model.PluginObjectState, error)
	// ReportPluginObject replaces what a job says of an object, and keeps
	// what was confirmed. It does nothing for an object that was deleted.
	ReportPluginObject(ctx context.Context, state *model.PluginObjectState) error
	// ConfirmPluginObject accepts what the plugin asks, if it still asks for
	// key, or returns ErrConflict.
	ConfirmPluginObject(ctx context.Context, id, key string) error

	// RecordObjectUses says that tools of a conversation worked on objects. An
	// object deleted since keeps the name and the models it had then.
	RecordObjectUses(ctx context.Context, uses []model.ObjectUse) error
	// ListObjectUses returns the uses since the conversation of the workspace
	// was last reset.
	ListObjectUses(ctx context.Context, workspaceID string) ([]model.ObjectUse, error)

	// GetPluginJob returns the last run of the job of a plugin, or
	// ErrNotFound.
	GetPluginJob(ctx context.Context, pluginID string) (*model.PluginJob, error)
	SavePluginJob(ctx context.Context, job *model.PluginJob) error
}
