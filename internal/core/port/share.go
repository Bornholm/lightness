package port

import (
	"context"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
)

// ShareStore keeps the public links and their copies.
type ShareStore interface {
	// CreateShare saves a share and its copy, and drops every expired one. It
	// returns ErrConflict when the owner would go past maxCount shares or
	// maxBytes in all.
	CreateShare(ctx context.Context, share *model.Share, data []byte, maxCount int, maxBytes int64) error
	// ShareByToken returns a share in force, or ErrNotFound.
	ShareByToken(ctx context.Context, token string, now time.Time) (*model.Share, error)
	ShareContent(ctx context.Context, id string) ([]byte, error)
	// ListShares returns the shares in force of an owner, or of everybody when
	// ownerID is empty, the latest first.
	ListShares(ctx context.Context, ownerID string, now time.Time) ([]model.Share, error)
	// DeleteShare removes a share of an owner, or of anybody when ownerID is
	// empty, and returns it. It returns ErrNotFound when there is none.
	DeleteShare(ctx context.Context, ownerID, id string) (*model.Share, error)
	DeleteWorkspaceShares(ctx context.Context, workspaceID string) error
}
