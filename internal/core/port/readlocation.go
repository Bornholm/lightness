package port

import (
	"context"
	"io"

	"github.com/bornholm/lightness/internal/core/model"
)

// Reader reads the files of a ReadLocation. It has no way to write.
type Reader interface {
	// Read opens a file. It returns ErrNotFound when the key is absent or
	// names something else than a file.
	Read(ctx context.Context, key string) (io.ReadCloser, error)
	// Scan returns the files whose key starts with prefix, as the one of a
	// Connector does. An empty prefix gives every file of the location, and
	// fails when its root is missing: a root renamed or not mounted must not
	// look like an empty one. S3 has no directories: only a missing bucket
	// fails there, not a prefix without objects.
	//
	// A scan cut by the deadline of ctx returns its error, and may return
	// the files seen so far with it: enough for a check, never for a job.
	Scan(ctx context.Context, prefix string) ([]ObjectInfo, error)
}

// Walker is a Reader that can leave directories out of a scan.
type Walker interface {
	// Walk is Scan on the whole location, without the directories enter
	// refuses nor what is under them. Enter gets the key of a directory. It
	// may be called from several goroutines. A storage without directories
	// gives every file: check the names.
	Walk(ctx context.Context, enter func(dir string) bool) ([]ObjectInfo, error)
}

// ReaderFactory opens a location for reading. It creates nothing.
type ReaderFactory interface {
	OpenReader(ctx context.Context, location *model.ReadLocation) (Reader, error)
}

// ReadLocationStore persists the read-only locations.
type ReadLocationStore interface {
	// ListReadLocations returns the locations of a user, or the ones of the
	// instance for an empty owner.
	ListReadLocations(ctx context.Context, ownerID string) ([]model.ReadLocation, error)
	GetReadLocation(ctx context.Context, id string) (*model.ReadLocation, error)
	// CreateUserReadLocation refuses a location past the limit of its owner
	// with ErrLimitReached.
	CreateUserReadLocation(ctx context.Context, location *model.ReadLocation, limit int) error
	SaveReadLocation(ctx context.Context, location *model.ReadLocation) error
	DeleteReadLocation(ctx context.Context, id string) error
}
