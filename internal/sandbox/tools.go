//go:build !wasip1

package sandbox

import (
	"github.com/bornholm/hardness/tools"
)

// Tools returns the names of the commands of hardness-tools.wasm, which the
// page registers with the shell and fetches when a script first runs one:
// unzip, tar, gzip, file, od, xxd... The module of the workspace leaves
// them out: their code would weigh on it for nothing.
func Tools() []string {
	infos := tools.List()
	names := make([]string, 0, len(infos))

	for _, info := range infos {
		names = append(names, info.Name)
	}

	return names
}
