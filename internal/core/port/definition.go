package port

import (
	"context"

	"github.com/bornholm/lightness/internal/core/model"
)

// DefinitionStore records what came from the definitions directory.
type DefinitionStore interface {
	ListDefinitions(ctx context.Context) ([]model.Definition, error)
	SaveDefinition(ctx context.Context, entry *model.Definition) error
	DeleteDefinition(ctx context.Context, kind model.DefinitionKind, key string) error
	// SetDefinitionEnabled turns a definition on or off. It answers
	// ErrNotFound for a definition that did not come from the definitions directory.
	SetDefinitionEnabled(ctx context.Context, kind model.DefinitionKind, key string, enabled bool) error
	// DefinitionsDisabled returns the keys of the definitions of a kind that
	// came from the definitions directory and are turned off.
	DefinitionsDisabled(ctx context.Context, kind model.DefinitionKind) (map[string]bool, error)
	// LastDefinitionSync returns the outcome of the last synchronization, or
	// ErrNotFound before the first.
	LastDefinitionSync(ctx context.Context) (*model.DefinitionSync, error)
	SaveDefinitionSync(ctx context.Context, sync *model.DefinitionSync) error
}
