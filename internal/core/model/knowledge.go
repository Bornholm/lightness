package model

import "time"

// KnowledgeBase is a set of documents the agent searches. An administrator
// manages the bases without an owner and grants them through the policies.
// A base with an owner is personal: only its owner sees it, changes it and
// lets their agent search it.
type KnowledgeBase struct {
	ID string `gorm:"primaryKey"`
	// OwnerID is the user a personal base belongs to, empty for an
	// administered base.
	OwnerID     string `gorm:"index;not null;default:''"`
	Name        string `gorm:"not null"`
	Description string
	// StorageID is the location that keeps the files deposited in the base.
	// Empty, the base takes no file: only workspaces feed it.
	StorageID string
	// CollectionID is the collection of the base in the engine.
	CollectionID string
	Status       KnowledgeBaseStatus `gorm:"index;not null"`
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// Personal reports whether a user, not an administrator, owns the base.
func (b *KnowledgeBase) Personal() bool {
	return b.OwnerID != ""
}

// KnowledgeBaseStatus is the lifecycle state of a base.
type KnowledgeBaseStatus string

const (
	KnowledgeBaseActive KnowledgeBaseStatus = "active"
	// KnowledgeBaseDeleted is gone for everybody. Its files and its index
	// are being purged.
	KnowledgeBaseDeleted KnowledgeBaseStatus = "deleted"
)

const (
	// MaxPersonalKnowledgeBases is how many personal bases one user keeps.
	MaxPersonalKnowledgeBases = 10
	// MaxKnowledgeDocuments is how many documents one base holds.
	MaxKnowledgeDocuments = 5_000
	// MaxKnowledgeFileBytes caps a file deposited in a base.
	MaxKnowledgeFileBytes = 50 << 20
)

// KnowledgeSourceKind tells where the documents of a source come from.
type KnowledgeSourceKind string

const (
	// KnowledgeSourceUpload holds the files deposited in the base. A base
	// has at most one.
	KnowledgeSourceUpload KnowledgeSourceKind = "upload"
	// KnowledgeSourceWorkspace follows the published revisions of a
	// workspace.
	KnowledgeSourceWorkspace KnowledgeSourceKind = "workspace"
)

// KnowledgeErrorSourceUnreadable is the error of a document whose file the
// owner of its workspace could not read. Unlike the other errors, it does
// not hold for the same file next time.
const KnowledgeErrorSourceUnreadable = "source_unreadable"

// KnowledgeSourceState says whether a source follows its origin.
type KnowledgeSourceState string

const (
	KnowledgeSourceReady KnowledgeSourceState = "ready"
	// KnowledgeSourceSuspended no longer follows its origin, for the reason
	// it records. What was indexed stays searchable.
	KnowledgeSourceSuspended KnowledgeSourceState = "suspended"
)

// KnowledgeSource is where the documents of a base come from.
type KnowledgeSource struct {
	ID     string              `gorm:"primaryKey"`
	BaseID string              `gorm:"index;not null"`
	Kind   KnowledgeSourceKind `gorm:"not null"`
	// OwnerID is the user whose workspace the source follows. It is the
	// owner of a personal base, or the administrator who added the source.
	OwnerID     string
	WorkspaceID string `gorm:"index"`
	// Prefix narrows a workspace source to a folder, without a trailing
	// slash. Empty, the whole workspace.
	Prefix string
	// Suffixes narrows a workspace source to some formats, as lower-case
	// extensions with their dot. Empty, every format the engine reads.
	Suffixes []string `gorm:"serializer:json"`
	// Revision is the last revision of the workspace the source read.
	Revision int
	State    KnowledgeSourceState `gorm:"not null"`
	// Reason is a stable code saying why the source is suspended.
	Reason string
	// SyncAfter is when the source reads its workspace again, nil when it
	// does not need to.
	SyncAfter *time.Time `gorm:"index"`
	CreatedAt time.Time
	UpdatedAt time.Time
}

// KnowledgeDocumentStatus is where the indexing of a document stands.
type KnowledgeDocumentStatus string

const (
	// KnowledgeDocumentPending waits for its first indexing.
	KnowledgeDocumentPending KnowledgeDocumentStatus = "pending"
	// KnowledgeDocumentReady is searchable in the version SHA256 names. A
	// newer version may be on its way in PendingSHA256.
	KnowledgeDocumentReady KnowledgeDocumentStatus = "ready"
	// KnowledgeDocumentFailed could not be indexed. Error says why.
	KnowledgeDocumentFailed KnowledgeDocumentStatus = "failed"
)

// KnowledgeDocument is a file of a source, by its path. Each version is
// indexed under its own engine source; the document names the one searches
// read.
type KnowledgeDocument struct {
	ID       string `gorm:"primaryKey"`
	BaseID   string `gorm:"index;not null"`
	SourceID string `gorm:"uniqueIndex:idx_knowledge_documents_path;not null"`
	Path     string `gorm:"uniqueIndex:idx_knowledge_documents_path;not null"`
	// SHA256 is the indexed version, empty before the first indexing.
	SHA256 string
	Size   int64
	// PendingSHA256 is the version being indexed, empty when none is.
	PendingSHA256 string
	PendingSize   int64
	Status        KnowledgeDocumentStatus `gorm:"not null"`
	// FailedSHA256 is the last version that could not be indexed, and
	// Error the stable code of why. The same version is not tried again.
	FailedSHA256 string
	Error        string
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// KnowledgeTaskKind is what a task does.
type KnowledgeTaskKind string

const (
	// KnowledgeTaskIndex indexes the pending version of a document.
	KnowledgeTaskIndex KnowledgeTaskKind = "index"
	// KnowledgeTaskPurge removes engine sources, and the objects a removed
	// base kept.
	KnowledgeTaskPurge KnowledgeTaskKind = "purge"
)

// KnowledgeTask is work on the index that survives a restart. A task that
// was running when the server stopped runs again from the start.
type KnowledgeTask struct {
	ID         string            `gorm:"primaryKey"`
	Kind       KnowledgeTaskKind `gorm:"index;not null"`
	BaseID     string            `gorm:"index;not null"`
	DocumentID string            `gorm:"index"`
	SHA256     string
	// Sources lists the engine sources a purge removes.
	Sources []string `gorm:"serializer:json"`
	// Collection is the engine collection a purge of a base removes.
	Collection string
	// ObjectsStorageID and ObjectsPrefix name the objects a purge of a
	// base removes from its location.
	ObjectsStorageID string
	ObjectsPrefix    string
	Running          bool `gorm:"index"`
	Attempts         int
	RunAfter         time.Time `gorm:"index"`
	CreatedAt        time.Time
}
