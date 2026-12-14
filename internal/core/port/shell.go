package port

import (
	"context"

	"github.com/bornholm/lightness/internal/core/model"
)

// ShellModuleStore persists the WebAssembly modules an administrator adds
// to the shell.
type ShellModuleStore interface {
	// SaveShellModule adds a module or replaces the one of the same name,
	// with its code, in one step. A replaced module keeps its creation
	// date and whether it is enabled. Adding one past max fails with
	// ErrConflict.
	SaveShellModule(ctx context.Context, module *model.ShellModule, code []byte, max int) error
	ListShellModules(ctx context.Context) ([]model.ShellModule, error)
	GetShellModule(ctx context.Context, name string) (*model.ShellModule, error)
	// GetShellModuleCode returns the code whose digest is sha256, when an
	// enabled module has it.
	GetShellModuleCode(ctx context.Context, sha256 string) (*model.ShellModule, []byte, error)
	// ShellModuleCode returns the code of a module, enabled or not.
	ShellModuleCode(ctx context.Context, name string) ([]byte, error)
	SetShellModuleEnabled(ctx context.Context, name string, enabled bool) error
	DeleteShellModule(ctx context.Context, name string) error
}
