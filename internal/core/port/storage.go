package port

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
)

// Connector keeps objects for lightness in one administered location.
//
// Keys are slash-separated relative paths chosen by the core. A segment may
// hold any character but a backslash or a control character, spaces and
// accents included, and is never empty, "." or "..". A connector never
// interprets them: it maps them under its configured root and refuses
// anything that would leave it.
//
// The contract is what a published revision relies on. A write is
// provisional until Commit moves it to its final key, and Commit either
// happens entirely or not at all from a reader's point of view. Every
// connector passes the suite in storagetest.
type Connector interface {
	// Read opens an object. It returns ErrNotFound when the key is absent.
	Read(ctx context.Context, key string) (io.ReadCloser, error)
	// Stat returns the size of an object, or ErrNotFound.
	Stat(ctx context.Context, key string) (int64, error)
	// WriteProvisional stores content under a key of the caller's staging
	// area, replacing what was there. A reader of final keys never sees it.
	WriteProvisional(ctx context.Context, key string, content io.Reader) error
	// Commit moves a provisional object to its final key. It is idempotent:
	// when the provisional object is gone and the final one exists, it
	// succeeds. It returns ErrNotFound when neither exists.
	Commit(ctx context.Context, provisionalKey, key string) error
	// Delete removes an object. A missing object is not an error.
	Delete(ctx context.Context, key string) error
	// DeletePrefix removes every object whose key starts with prefix, which
	// ends with "/". A missing prefix is not an error.
	DeletePrefix(ctx context.Context, prefix string) error
	// List returns the keys starting with prefix, sorted.
	List(ctx context.Context, prefix string) ([]string, error)
	// Scan returns the objects starting with prefix, sorted by key, with
	// their size and a tag that changes whenever their content does. An empty
	// prefix gives every object, and fails when the root is missing.
	Scan(ctx context.Context, prefix string) ([]ObjectInfo, error)
}

// ObjectInfo describes an object a Scan found.
type ObjectInfo struct {
	Key  string
	Size int64
	// Tag is the version of the object the backend reports: an ETag, or a
	// modification time and size. Opaque: only compared for equality.
	Tag string
}

// ConnectorFactory opens the connector of a storage location from its kind
// and its configuration. A personal location is opened with its sealed
// secrets and behind the guard on outgoing connections.
type ConnectorFactory interface {
	Open(ctx context.Context, location *model.StorageLocation) (Connector, error)
}

// ErrLimitReached is returned when a creation would go over a count limit.
var ErrLimitReached = errors.New("limit reached")

// ErrStorageFull is returned for a write the storage has no room for.
var ErrStorageFull = errors.New("storage full")

// ErrAccountNotLinked means that a location needs an account its owner did not
// link, or a right they did not give.
var ErrAccountNotLinked = errors.New("account not linked")

// WorkspaceStore persists storage locations, workspaces, revisions and
// templates.
type WorkspaceStore interface {
	// ListStorages returns the administered locations, never a personal
	// one.
	ListStorages(ctx context.Context) ([]model.StorageLocation, error)
	// ListUserStorages returns the personal locations of a user.
	ListUserStorages(ctx context.Context, ownerID string) ([]model.StorageLocation, error)
	// GetStorage returns a location, administered or personal. The caller
	// checks the owner.
	GetStorage(ctx context.Context, id string) (*model.StorageLocation, error)
	SaveStorage(ctx context.Context, location *model.StorageLocation) error
	// CreateUserStorage inserts a personal location unless its owner
	// already holds limit of them, in which case it returns
	// ErrLimitReached.
	CreateUserStorage(ctx context.Context, location *model.StorageLocation, limit int) error
	DeleteStorage(ctx context.Context, id string) error

	// CreateWorkspace inserts a workspace, usually in the creating state.
	CreateWorkspace(ctx context.Context, workspace *model.Workspace) error
	// GetWorkspace returns a workspace whatever its state and owner. The
	// service decides what the caller may see.
	GetWorkspace(ctx context.Context, id string) (*model.Workspace, error)
	// ListWorkspaces returns the active workspaces of an owner.
	ListWorkspaces(ctx context.Context, ownerID string) ([]model.Workspace, error)
	// ListWorkspacesByStatus serves the administration.
	ListWorkspacesByStatus(ctx context.Context, status model.WorkspaceStatus) ([]model.Workspace, error)
	// UpdateWorkspace saves the mutable descriptive fields: name, model,
	// status, deletion date.
	UpdateWorkspace(ctx context.Context, workspace *model.Workspace) error
	// ChooseWorkspaceObjects replaces the objects of plugins the user took
	// out and turned on, with the model selected, in one write. It returns
	// ErrConflict when a turn is open, or when these are no longer as before.
	ChooseWorkspaceObjects(ctx context.Context, before, after *model.Workspace) error

	// PublishRevision makes a revision the current one, atomically, if and
	// only if the workspace is still at baseRevision with leaseEpoch. With
	// activate, a creating workspace becomes active in the same
	// transaction. It returns ErrConflict when the condition fails.
	PublishRevision(ctx context.Context, revision *model.Revision, baseRevision int, leaseEpoch int64, activate bool) error
	GetRevision(ctx context.Context, workspaceID string, number int) (*model.Revision, error)
	// FindRevisionByOperation returns the revision a batch produced, or
	// ErrNotFound.
	FindRevisionByOperation(ctx context.Context, workspaceID, operationID string) (*model.Revision, error)

	// AcquireLease gives the write lease to holder when it is free, already
	// held by holder, stale since before staleBefore, or when takeover is
	// set. It returns the workspace as it is afterwards; the caller compares
	// the holder.
	AcquireLease(ctx context.Context, workspaceID, holder string, takeover bool, now, staleBefore time.Time) (*model.Workspace, error)
	// TouchLease records that the holder is alive.
	TouchLease(ctx context.Context, workspaceID, holder string, now time.Time) error

	// FolderOverlaps tells whether a workspace of a location, whatever its
	// status, has its folder in one of ancestors, or under folder.
	FolderOverlaps(ctx context.Context, storageID, folder string, ancestors []string) (bool, error)
	// ReleaseFolder forgets the folder of a deleted workspace, once its
	// files are gone: another workspace may then use it.
	ReleaseFolder(ctx context.Context, workspaceID string) error

	// ListSyncEntries returns the last agreed state of every file of the
	// folder of a workspace.
	ListSyncEntries(ctx context.Context, workspaceID string) ([]model.WorkspaceSyncEntry, error)
	// SaveSyncEntries writes entries, replacing those of the same path.
	SaveSyncEntries(ctx context.Context, entries []model.WorkspaceSyncEntry) error
	// DeleteSyncEntries removes the entries of paths of a workspace.
	DeleteSyncEntries(ctx context.Context, workspaceID string, paths []string) error
	// SyncContentHanded tells whether an entry of a workspace saw a content
	// of the folder with this digest.
	SyncContentHanded(ctx context.Context, workspaceID, sha string) (bool, error)
	// ClearSyncEntries removes every entry of a workspace.
	ClearSyncEntries(ctx context.Context, workspaceID string) error

	ListTemplates(ctx context.Context) ([]model.WorkspaceTemplate, error)
	// DefinitionsDisabled returns the keys of the definitions of a kind
	// that came from the directory of definitions and are turned off.
	DefinitionsDisabled(ctx context.Context, kind model.DefinitionKind) (map[string]bool, error)
	// PublishedTemplate returns the latest published version of a
	// template, or ErrNotFound.
	PublishedTemplate(ctx context.Context, key string) (*model.WorkspaceTemplate, error)
	GetTemplate(ctx context.Context, key string, version int) (*model.WorkspaceTemplate, error)
	// PublishTemplate stores a new immutable version of a template, with
	// the next version number.
	PublishTemplate(ctx context.Context, template *model.WorkspaceTemplate) error
	DeleteTemplate(ctx context.Context, key string) error
}
