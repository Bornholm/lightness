package sandbox

import (
	"slices"
	"sync"

	"github.com/bornholm/hardness/api"
	"github.com/bornholm/hardness/shell"
	"github.com/bornholm/hardness/vfs"
)

var (
	commandsOnce sync.Once
	commands     *shell.Shell
)

// CommandTaken tells whether name is already a command or a builtin of the
// shell, or one of its tools. A host command cannot take such a name:
// hardness refuses to register it, and the module would not start.
func CommandTaken(name string) bool {
	if shell.IsBuiltin(name) || slices.Contains(Tools(), name) {
		return true
	}

	load()

	// Without the list, every name counts as taken: a refusal is better
	// than a module that does not start.
	return commands == nil || commands.Has(name)
}

// Commands returns the sorted names of the commands of the shell, its
// tools included, without its builtins: the same hardness runs in the
// browser.
func Commands() []string {
	load()

	if commands == nil {
		return nil
	}

	names := append(commands.Commands(), Tools()...)
	slices.Sort(names)

	return slices.Compact(names)
}

func load() {
	commandsOnce.Do(func() {
		session, err := api.NewSession(api.Options{FS: vfs.NewMemory(vfs.MemoryOptions{})})
		if err == nil {
			commands = session.Shell()
		}
	})
}
