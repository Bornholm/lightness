package plugin

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/pkg/errors"
)

// validateStorage checks and resolves the durable directory and the
// read-only paths of the descriptor, read in dir.
func (d *Descriptor) validateStorage(dir string) error {
	if d.DataDir != "" {
		if !filepath.IsAbs(d.DataDir) {
			d.DataDir = filepath.Join(dir, d.DataDir)
		}

		path, err := filepath.Abs(d.DataDir)
		if err != nil {
			return errors.Wrap(err, "data_dir")
		}
		d.DataDir = path

		// A plugin that could write its descriptor or its binary would
		// choose its own limits at the next start.
		data := resolvePath(d.DataDir)
		if within(resolvePath(dir), data) {
			return errors.New("data_dir: the directory holds the descriptors of the plugins")
		}
		if within(resolvePath(d.Path), data) {
			return errors.New("data_dir: the directory holds the binary of the plugin")
		}
	}

	for i, path := range d.ReadOnly {
		if !filepath.IsAbs(path) {
			return errors.Errorf("read_only: %q is not an absolute path", path)
		}

		path = filepath.Clean(path)
		resolved := resolvePath(path)
		if resolved == string(filepath.Separator) {
			return errors.New("read_only: the root of the host is not a path to give a plugin")
		}
		if d.DataDir != "" && within(resolved, resolvePath(d.DataDir)) {
			return errors.Errorf("read_only: %s is in data_dir, which the plugin may write", path)
		}

		d.ReadOnly[i] = path
	}

	return nil
}

// resolvePath follows the symbolic links of the part of path that exists.
func resolvePath(path string) string {
	path = filepath.Clean(path)
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}

	rest := ""
	for current := path; ; {
		if resolved, err := filepath.EvalSymlinks(current); err == nil {
			return filepath.Join(resolved, rest)
		}

		parent := filepath.Dir(current)
		if parent == current {
			return path
		}

		rest = filepath.Join(filepath.Base(current), rest)
		current = parent
	}
}

// within tells whether path is dir or lies under it. Both are clean.
func within(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)

	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// prepareDataDir creates the durable directory of a plugin, for its account,
// when it does not exist. The parent must exist, so that a mistyped path is
// an error rather than a new tree. An existing directory is left as it is.
func prepareDataDir(path string, iso isolation) error {
	err := os.Mkdir(path, 0o700)
	if err == nil {
		return errors.Wrap(iso.chown(path), "give the data directory to the plugin account")
	}
	if !os.IsExist(err) {
		return errors.Wrap(err, "create the data directory")
	}

	info, err := os.Stat(path)
	if err != nil {
		return errors.Wrap(err, "data directory")
	}
	if !info.IsDir() {
		return errors.Errorf("data_dir: %s is not a directory", path)
	}

	return nil
}

// missingPaths returns the paths that do not exist.
func missingPaths(paths []string) []string {
	var missing []string
	for _, path := range paths {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			missing = append(missing, path)
		}
	}

	return missing
}
