package model

import "time"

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
	// SealedSecrets holds the secrets the owner of a personal location
	// typed, by field key, encrypted with the instance key. The server
	// opens them only to connect, and never sends them back.
	SealedSecrets map[string][]byte `gorm:"serializer:json"`
	// QuotaBytes caps one workspace on this location, 0 for no cap beyond
	// the policy.
	QuotaBytes int64
	Enabled    bool
	CreatedAt  time.Time
	UpdatedAt  time.Time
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
	ID        string          `gorm:"primaryKey"`
	OwnerID   string          `gorm:"index;not null"`
	Name      string          `gorm:"not null"`
	StorageID string          `gorm:"index;not null"`
	Status    WorkspaceStatus `gorm:"index;not null"`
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
	// KnowledgeBases are the bases the agent of the workspace searches,
	// within what the policy allows at each call.
	KnowledgeBases []string `gorm:"serializer:json"`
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
