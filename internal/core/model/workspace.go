package model

import (
	"strconv"
	"strings"
	"time"
)

// StorageLocation is a place where workspaces keep their files. It is
// shared as a location, not as a folder: each workspace gets its own
// namespace inside.
//
// An administrator manages the locations without an owner. A location with
// an owner is personal: its owner created it, and nobody else sees, picks or
// changes it.
type StorageLocation struct {
	ID   string `gorm:"primaryKey"`
	Name string `gorm:"not null"`
	// OwnerID is the user a personal location belongs to, empty for an
	// administered location.
	OwnerID string `gorm:"index;not null;default:''"`
	// Kind is a connector name: local-server, s3 or webdav.
	Kind string `gorm:"not null"`
	// Config holds the non-secret settings and, for an administered
	// location, the secret references of the connector. Never a secret.
	Config map[string]string `gorm:"serializer:json"`
	// SealedSecrets holds the secrets typed in a form, by field key,
	// encrypted with the instance key. The server opens them only to connect,
	// and never sends them back. An administered location has either a sealed
	// secret or a reference for a field, not both.
	SealedSecrets map[string][]byte `gorm:"serializer:json"`
	// QuotaBytes caps one workspace on this location, 0 for no cap beyond
	// the policy.
	QuotaBytes int64
	// ReadableFiles puts the files of each new workspace under their real
	// names in its folder, and takes back what is changed there. The
	// contents then take twice their size on the location.
	ReadableFiles bool
	Enabled       bool
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// Personal reports whether a user, not an administrator, owns the location.
func (l *StorageLocation) Personal() bool {
	return l.OwnerID != ""
}

// MaxPersonalStorages is how many personal locations one user may keep.
const MaxPersonalStorages = 10

// WorkspaceStatus is the lifecycle state of a workspace.
type WorkspaceStatus string

const (
	// WorkspaceCreating is not visible yet: its first revision is being
	// published.
	WorkspaceCreating WorkspaceStatus = "creating"
	WorkspaceActive   WorkspaceStatus = "active"
	// WorkspaceDeleted is gone for its owner; its objects are being, or
	// have been, removed.
	WorkspaceDeleted WorkspaceStatus = "deleted"
	// WorkspaceCleanupFailed is gone for its owner, but objects remain in
	// the connector. An administrator retries.
	WorkspaceCleanupFailed WorkspaceStatus = "cleanup_failed"
)

// Workspace is a private unit of work: files, one conversation and one
// selected model.
type Workspace struct {
	// ID is opaque and random. It names the workspace namespace in the
	// storage location, so two workspaces with the same name never meet.
	ID        string `gorm:"primaryKey"`
	OwnerID   string `gorm:"index;not null"`
	Name      string `gorm:"not null"`
	StorageID string `gorm:"index;not null;uniqueIndex:idx_workspace_folder,priority:1"`
	// Folder is where the workspace lives in its location, named after it:
	// "<sub-folder>/<slug>-<short id>". Fixed at creation. Empty for a
	// workspace made before readable folders, which lives under ws/<id>/.
	// The unique index ignores the empty folders of those: SQLite counts
	// every NULL apart, and an empty folder is stored as NULL.
	Folder *string         `gorm:"uniqueIndex:idx_workspace_folder,priority:2"`
	Status WorkspaceStatus `gorm:"index;not null"`
	// Revision is the number of the published revision, 0 before the
	// first.
	Revision int
	// ModelID is the LLM model the user selected.
	ModelID string
	// TemplateKey and TemplateVersion record what the workspace was
	// created from, when it was not created empty.
	TemplateKey     string
	TemplateVersion int
	// Restriction narrows the role's rights, as the template asked.
	Restriction map[ResourceKind][]string `gorm:"serializer:json"`
	// ExcludedObjects are the objects of plugins the user keeps from the
	// agent of this workspace, among those the role allows.
	ExcludedObjects []string `gorm:"serializer:json"`
	// IncludedObjects are those the user turned on among the objects kept to
	// some models. Such an object is off until then: it narrows the models of
	// the workspace.
	IncludedObjects []string `gorm:"serializer:json"`
	// UsedBytes is the size of the published revision.
	UsedBytes int64

	// LeaseEpoch increases each time the write lease changes hands. A
	// commit carrying an older epoch is refused.
	LeaseEpoch  int64
	LeaseHolder string
	LeaseSeenAt time.Time

	CreatedAt time.Time
	UpdatedAt time.Time
	DeletedAt *time.Time
}

// DataFolder is the folder, below the folder of a workspace, where
// lightness keeps its own data. A workspace path may not start with it.
const DataFolder = ".lightness"

// FolderName is the folder of a workspace, "" for one under ws/<id>/.
func (w *Workspace) FolderName() string {
	if w.Folder == nil {
		return ""
	}

	return *w.Folder
}

// StoragePrefix is the prefix of every key of the workspace.
func (w *Workspace) StoragePrefix() string {
	if folder := w.FolderName(); folder != "" {
		return folder + "/"
	}

	return "ws/" + w.ID + "/"
}

// dataPrefix is where lightness keeps the contents and the revisions.
func (w *Workspace) dataPrefix() string {
	if folder := w.FolderName(); folder != "" {
		return folder + "/" + DataFolder + "/"
	}

	return "ws/" + w.ID + "/"
}

// ObjectKey is the key of a content, by its digest.
func (w *Workspace) ObjectKey(sha string) string {
	return w.dataPrefix() + "objects/" + sha
}

// StagingKey is the key of a content not committed yet.
func (w *Workspace) StagingKey(sha string) string {
	return w.dataPrefix() + "staging/" + sha
}

// RevisionKey is the key of the copy of a revision's manifest.
func (w *Workspace) RevisionKey(number int) string {
	return w.dataPrefix() + "revisions/" + strconv.Itoa(number) + ".json"
}

// FileKey is the key of a file under its real name, "" for a workspace
// without a folder.
func (w *Workspace) FileKey(path string) string {
	if folder := w.FolderName(); folder != "" {
		return folder + "/" + path
	}

	return ""
}

// Reserved tells a workspace path that lightness keeps for itself in a
// workspace with a folder.
func (w *Workspace) Reserved(path string) bool {
	return w.FolderName() != "" && (path == DataFolder || strings.HasPrefix(path, DataFolder+"/"))
}

// WorkspaceSyncEntry is the last state of a file that lightness and the
// folder of its workspace agree on: the same content, which the location
// reported under Tag. A change on one side is told from this state.
type WorkspaceSyncEntry struct {
	WorkspaceID string `gorm:"primaryKey"`
	Path        string `gorm:"primaryKey"`
	SHA256      string `gorm:"not null"`
	Tag         string `gorm:"not null"`
	// SeenTag and SeenSHA256 are a change of the folder that a
	// synchronisation handed to the browser, not published yet. Landed
	// is the path it lands at in the workspace: the same path, or the
	// copy kept apart in a conflict. Until the content of Landed is
	// SeenSHA256, lightness writes nothing over the change.
	SeenTag    string
	SeenSHA256 string
	Landed     string
	UpdatedAt  time.Time
}

// FileEntry is one path of a manifest.
type FileEntry struct {
	// SHA256 is the hex digest of the content. It is the version of the
	// file. Empty for a directory.
	SHA256 string `json:"sha256,omitempty"`
	Size   int64  `json:"size,omitempty"`
	Mode   uint32 `json:"mode,omitempty"`
	Dir    bool   `json:"dir,omitempty"`
}

// Manifest maps the normalized relative paths of a revision to their
// content.
type Manifest map[string]FileEntry

// Revision is an immutable published state of a workspace.
type Revision struct {
	WorkspaceID string `gorm:"primaryKey"`
	Number      int    `gorm:"primaryKey;autoIncrement:false"`
	// OperationID identifies the batch that produced the revision. A
	// replayed batch is recognised by it.
	OperationID string   `gorm:"index;not null"`
	Manifest    Manifest `gorm:"serializer:json"`
	Bytes       int64
	CreatedAt   time.Time
}

// Origin tells who asked for a mutation. The read-before-write rule depends
// on it.
type Origin string

const (
	OriginHuman  Origin = "human"
	OriginAgent  Origin = "agent"
	OriginPlugin Origin = "plugin"
	// OriginSystem is the server itself: template instantiation.
	OriginSystem Origin = "system"
	// OriginSync is a change made in the folder of the workspace, on its
	// location, that a synchronisation brought back.
	OriginSync Origin = "sync"
)

// NeedsRead reports whether a mutation of an existing file by this origin
// requires a prior read of its current version.
func (o Origin) NeedsRead() bool {
	return o == OriginAgent || o == OriginPlugin
}

// Upsert is a file created or replaced by a batch.
type Upsert struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256,omitempty"`
	Size   int64  `json:"size,omitempty"`
	Mode   uint32 `json:"mode,omitempty"`
	Dir    bool   `json:"dir,omitempty"`
	Origin Origin `json:"origin"`
	// ReadVersion is the version the origin read before writing, when the
	// file existed.
	ReadVersion string `json:"read_version,omitempty"`
}

// Removal is a path removed by a batch, with everything below it.
type Removal struct {
	Path   string `json:"path"`
	Origin Origin `json:"origin"`
	// ReadVersions maps each removed file to the version the origin read.
	ReadVersions map[string]string `json:"read_versions,omitempty"`
}

// Batch is a set of changes published as one revision, or not at all.
type Batch struct {
	OperationID  string    `json:"operation_id"`
	BaseRevision int       `json:"base_revision"`
	LeaseEpoch   int64     `json:"lease_epoch"`
	Removed      []Removal `json:"removed"`
	Upserts      []Upsert  `json:"upserts"`
}

// TemplateFile is a file a template puts in a new workspace.
type TemplateFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// TemplateDependency is something a template needs to exist and be allowed.
type TemplateDependency struct {
	Kind     ResourceKind `json:"kind"`
	ID       string       `json:"id"`
	Required bool         `json:"required"`
}

// TemplateSpec is the content of a template version.
type TemplateSpec struct {
	Description  string               `json:"description,omitempty"`
	Files        []TemplateFile       `json:"files,omitempty"`
	Dependencies []TemplateDependency `json:"dependencies,omitempty"`
	// DefaultModel is proposed at creation when the user may use it.
	DefaultModel string `json:"default_model,omitempty"`
	// Restrictions narrow the role's rights in workspaces created from
	// the template. They can never widen them.
	Restrictions map[ResourceKind][]string `json:"restrictions,omitempty"`
	// Starters are the first messages a workspace made from the template
	// suggests while its conversation is empty.
	Starters []string `json:"starters,omitempty"`
}

// WorkspaceTemplate is one immutable version of a workspace template.
type WorkspaceTemplate struct {
	Key         string        `gorm:"primaryKey"`
	Version     int           `gorm:"primaryKey;autoIncrement:false"`
	Name        string        `gorm:"not null"`
	Status      RuleSetStatus `gorm:"index;not null"`
	Spec        TemplateSpec  `gorm:"serializer:json"`
	UpdatedAt   time.Time
	PublishedAt *time.Time
}
