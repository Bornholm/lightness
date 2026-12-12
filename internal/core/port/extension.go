package port

import (
	"context"

	"github.com/bornholm/lightness/internal/core/model"
)

// ExtensionStore persists the installed Web extensions and their files.
type ExtensionStore interface {
	// SaveExtension installs a version: it replaces the previous one and
	// its files in one step.
	SaveExtension(ctx context.Context, extension *model.Extension, files []model.ExtensionFile) error
	GetExtension(ctx context.Context, id string) (*model.Extension, error)
	ListExtensions(ctx context.Context) ([]model.Extension, error)
	// UpdateExtension changes the status, the approved capabilities and
	// the priority of an installed extension.
	UpdateExtension(ctx context.Context, extension *model.Extension) error
	DeleteExtension(ctx context.Context, id string) error
	GetExtensionFile(ctx context.Context, id, path string) (*model.ExtensionFile, error)
}
