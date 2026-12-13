// Package defaults holds the Web extensions lightness ships with: the PDF
// viewer, the HTML preview and the memory. The server installs them when it
// starts, so that they work without a step of the administrator.
package defaults

import (
	"embed"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/pkg/errors"
)

// distFS holds the packages built by make extensions. Only a placeholder is
// committed: without the build, the server ships no extension.
//
//go:embed all:dist
var distFS embed.FS

// Packages returns the zip of each default extension, in the order of their
// file names.
func Packages() ([][]byte, error) {
	entries, err := fs.ReadDir(distFS, "dist")
	if err != nil {
		return nil, errors.WithStack(err)
	}

	names := []string{}

	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".zip") {
			names = append(names, entry.Name())
		}
	}

	slices.Sort(names)

	packages := make([][]byte, 0, len(names))

	for _, name := range names {
		data, err := fs.ReadFile(distFS, path.Join("dist", name))
		if err != nil {
			return nil, errors.WithStack(err)
		}

		packages = append(packages, data)
	}

	return packages, nil
}
