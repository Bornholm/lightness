package port

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
)

var (
	// ErrKnowledgeUnsupported reports a file format the engine cannot index.
	ErrKnowledgeUnsupported = errors.New("unsupported format")
	// ErrKnowledgeNoText reports a file without text to index, such as a
	// scanned PDF.
	ErrKnowledgeNoText = errors.New("no text to index")
	// ErrKnowledgeCursor reports a search cursor the engine cannot resume
	// from.
	ErrKnowledgeCursor = errors.New("invalid search cursor")
)

// KnowledgeHit is a document a search found, with its matching sections,
// best first.
type KnowledgeHit struct {
	// Source is the engine source the document was indexed under.
	Source   string
	Score    float64
	Sections []KnowledgeHitSection
}

// KnowledgeHitSection is a matching section: its title, when it starts with
// a heading, and the beginning of its text.
type KnowledgeHitSection struct {
	ID      string
	Title   string
	Excerpt string
}

// KnowledgeSection is the full text of a section, subsections included, with
// the engine source of its document.
type KnowledgeSection struct {
	ID      string
	Source  string
	Content string
}

// KnowledgeEngine indexes the documents of the knowledge bases and searches
// them. Each base is a collection. Each version of a document is indexed
// under a source the caller chooses.
type KnowledgeEngine interface {
	// Supports reports whether a file name has an extension the engine
	// indexes.
	Supports(filename string) bool
	// Extensions lists the extensions the engine indexes.
	Extensions() []string
	CreateCollection(ctx context.Context, label string) (string, error)
	// DeleteCollection removes a collection with everything indexed in it.
	// An unknown collection is not an error.
	DeleteCollection(ctx context.Context, id string) error
	// Index indexes a file within the call. It returns an error wrapping
	// ErrKnowledgeUnsupported or ErrKnowledgeNoText when the file cannot be
	// indexed whatever the attempt.
	Index(ctx context.Context, collection, source, filename string, r io.Reader) error
	// Delete removes what was indexed under source. An unknown source is
	// not an error.
	Delete(ctx context.Context, source string) error
	// Search looks in the given collections only, which must not be empty,
	// before any ranking.
	Search(ctx context.Context, query string, collections []string, limit int, cursor string) ([]KnowledgeHit, string, error)
	// Sections returns the given sections. Unknown ones are left out.
	Sections(ctx context.Context, ids []string) ([]KnowledgeSection, error)
}

// KnowledgeStore persists the knowledge bases, their sources, their
// documents and the tasks on the index.
type KnowledgeStore interface {
	// ListKnowledgeBases returns the active bases of an owner, or the
	// administered ones when ownerID is empty.
	ListKnowledgeBases(ctx context.Context, ownerID string) ([]model.KnowledgeBase, error)
	// GetKnowledgeBase returns a base whatever its state and owner. The
	// service decides what the caller may see.
	// ListAllKnowledgeBases returns every active base, personal or not.
	ListAllKnowledgeBases(ctx context.Context) ([]model.KnowledgeBase, error)
	GetKnowledgeBase(ctx context.Context, id string) (*model.KnowledgeBase, error)
	// CreateKnowledgeBase inserts a base. For a personal base, it returns
	// ErrLimitReached when the owner already holds limit active bases.
	CreateKnowledgeBase(ctx context.Context, base *model.KnowledgeBase, limit int) error
	// SaveKnowledgeBase saves the descriptive fields of a base.
	SaveKnowledgeBase(ctx context.Context, base *model.KnowledgeBase) error
	// DeleteKnowledgeBase marks a base deleted, removes its sources, its
	// documents and its pending tasks, and queues purge, all in one
	// transaction.
	DeleteKnowledgeBase(ctx context.Context, id string, purge *model.KnowledgeTask, now time.Time) error
	// RemoveKnowledgeBase forgets a deleted base once it is purged.
	RemoveKnowledgeBase(ctx context.Context, id string) error

	ListKnowledgeSources(ctx context.Context, baseID string) ([]model.KnowledgeSource, error)
	GetKnowledgeSource(ctx context.Context, id string) (*model.KnowledgeSource, error)
	// UploadSource returns the source of the files deposited in a base,
	// creating it when the base has none.
	UploadSource(ctx context.Context, baseID string, now time.Time) (*model.KnowledgeSource, error)
	// CreateKnowledgeSource inserts a workspace source. A base following
	// the same folder of the same workspace already gives ErrConflict.
	CreateKnowledgeSource(ctx context.Context, source *model.KnowledgeSource) error
	// SaveKnowledgeSource saves where a source stands: revision, state,
	// reason.
	SaveKnowledgeSource(ctx context.Context, source *model.KnowledgeSource) error
	// DeleteKnowledgeSource deletes a source with its documents, and queues
	// the purge of what the engine holds of them, in one transaction.
	DeleteKnowledgeSource(ctx context.Context, id string, purgeSource func(documentID, sha string) string, now time.Time) error
	// ScheduleWorkspaceSources asks the sources that follow a workspace to
	// read it again at the given time, unless they are already due sooner.
	ScheduleWorkspaceSources(ctx context.Context, workspaceID string, at time.Time) error
	// ScheduleKnowledgeSource asks a source to read its workspace again at
	// the given time.
	ScheduleKnowledgeSource(ctx context.Context, id string, at time.Time) error
	// ScheduleFollowingSources asks every source that follows a workspace
	// and is not suspended to read it at the given time, unless it is
	// already due.
	ScheduleFollowingSources(ctx context.Context, at time.Time) error
	// ClaimDueKnowledgeSource takes the next source due to read its
	// workspace, clearing its due time, or returns ErrNotFound.
	ClaimDueKnowledgeSource(ctx context.Context, now time.Time) (*model.KnowledgeSource, error)
	// ResetKnowledgeBase points an active base at a new, empty collection
	// and queues the indexing of every document again, in the version it
	// had indexed or was waiting to index. Its workspace sources read their
	// workspace again.
	ResetKnowledgeBase(ctx context.Context, baseID, collectionID string, now time.Time) error
	// ListSourceDocuments returns the documents of a source.
	ListSourceDocuments(ctx context.Context, sourceID string) ([]model.KnowledgeDocument, error)

	ListKnowledgeDocuments(ctx context.Context, baseID string) ([]model.KnowledgeDocument, error)
	GetKnowledgeDocument(ctx context.Context, id string) (*model.KnowledgeDocument, error)
	// KnowledgeObjectUsed tells whether a document of a base refers to a
	// version, indexed, pending or failed.
	KnowledgeObjectUsed(ctx context.Context, baseID, sha string) (bool, error)
	// CountKnowledgeDocuments counts the documents of a base.
	CountKnowledgeDocuments(ctx context.Context, baseID string) (int64, error)
	// PutKnowledgeDocument records a version of the file at the path of a
	// source as pending, and queues its indexing, in one transaction. A
	// new path is refused with ErrLimitReached when the base already holds
	// limit documents. A version already indexed or already pending gives
	// the document as it is, and no task. A version the document no longer
	// refers to is purged, by the engine source purgeSource names.
	PutKnowledgeDocument(ctx context.Context, document *model.KnowledgeDocument, limit int, purgeSource func(baseID, documentID, sha string) string, now time.Time) (*model.KnowledgeDocument, error)
	// RemoveKnowledgeDocument deletes a document and queues the purge of
	// its engine sources, in one transaction.
	RemoveKnowledgeDocument(ctx context.Context, id string, purge *model.KnowledgeTask) error
	// SettleKnowledgeDocument ends the indexing of a version of a document
	// of baseID. When it is still the pending one, it becomes the indexed
	// one, or the failure is recorded when errorCode is set. Otherwise
	// superseded is true. A version that is not searched, or stops being
	// searched, is queued for purge under the source purgeSource gives.
	SettleKnowledgeDocument(ctx context.Context, baseID, documentID, sha, errorCode string, purgeSource func(sha string) string, now time.Time) (superseded bool, err error)

	// ClaimKnowledgeTask marks the next due task running and returns it,
	// or ErrNotFound when there is none.
	ClaimKnowledgeTask(ctx context.Context, now time.Time) (*model.KnowledgeTask, error)
	// RetryKnowledgeTask puts a running task back, to run after.
	RetryKnowledgeTask(ctx context.Context, id string, after time.Time) error
	DeleteKnowledgeTask(ctx context.Context, id string) error
	// ReleaseKnowledgeTasks puts back every task marked running, at start:
	// they were interrupted.
	ReleaseKnowledgeTasks(ctx context.Context) error
}
