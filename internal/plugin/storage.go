package plugin

import (
	"os"
	"path/filepath"
	"slices"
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
		for _, path := range systemReadOnly {
			if overlap(resolvePath(path), data) {
				return errors.Errorf("data_dir: the directory overlaps %s, which every plugin may run files from", path)
			}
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
		// The descriptors hold the settings of the other plugins.
		if overlap(resolved, resolvePath(dir)) {
			return errors.Errorf("read_only: %s overlaps the directory of the descriptors", path)
		}
		// The rights of nested paths add up: a file the plugin wrote would
		// become one it may run.
		if d.DataDir != "" && overlap(resolved, resolvePath(d.DataDir)) {
			return errors.Errorf("read_only: %s overlaps data_dir, which the plugin may write", path)
		}

		d.ReadOnly[i] = path
	}

	if len(d.Optional) == 0 {
		return nil
	}

	optional := make(map[string]string, len(d.Optional))
	for path, without := range d.Optional {
		clean := filepath.Clean(path)
		if !slices.Contains(d.ReadOnly, clean) {
			return errors.Errorf("optional: %q is not a path of read_only", path)
		}
		if without = strings.TrimSpace(without); without == "" {
			return errors.Errorf("optional: %s does not say what its absence changes", path)
		}
		if _, ok := optional[clean]; ok {
			return errors.Errorf("optional: %s is given twice", clean)
		}
		optional[clean] = without
	}
	d.Optional = optional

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

func overlap(a, b string) bool { return within(a, b) || within(b, a) }

// refuseSharedStorage refuses the descriptors whose durable directory
// overlaps the one of a descriptor before them, then those whose read-only
// paths overlap the durable directory of another plugin: they would read, and
// run, what that plugin writes.
func refuseSharedStorage(descriptors []loaded) {
	owners := map[string]string{}

	for i := range descriptors {
		d := &descriptors[i]
		if d.err != nil || d.DataDir == "" {
			continue
		}

		data := resolvePath(d.DataDir)
		for other, id := range owners {
			if overlap(data, other) {
				d.err = errors.Errorf("data_dir: the plugin %s already uses %s", id, other)
			}
		}
		if d.err == nil {
			owners[data] = d.ID
		}
	}

	for i := range descriptors {
		d := &descriptors[i]
		if d.err != nil {
			continue
		}

		for _, path := range d.ReadOnly {
			for data, id := range owners {
				if id != d.ID && overlap(resolvePath(path), data) {
					d.err = errors.Errorf("read_only: %s overlaps the data directory of the plugin %s", path, id)
				}
			}
		}
	}
}

// prepareDataDir creates the durable directory of a plugin, for its account,
// when it does not exist. The parent must exist, so that a mistyped path is
// an error rather than a new tree. An existing directory is left as it is.
func prepareDataDir(path string, iso isolation) error {
	err := os.Mkdir(path, 0o700)
	if err == nil {
		if err := iso.chown(path); err != nil {
			// Left behind, it would pass for a directory of the operator.
			_ = os.Remove(path)
			return errors.Wrap(err, "give the data directory to the plugin account")
		}

		return nil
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

// missingPaths returns the read-only paths that do not exist or cannot be
// looked up, and apart the optional ones that do not exist. An optional path
// that is there but out of reach is a fault like any other.
func (d *Descriptor) missingPaths() (missing, absent []string) {
	for _, path := range d.ReadOnly {
		_, err := os.Stat(path)
		if err == nil {
			continue
		}
		if _, ok := d.Optional[path]; ok && errors.Is(err, os.ErrNotExist) {
			absent = append(absent, path)
		} else {
			missing = append(missing, path)
		}
	}

	return missing, absent
}
