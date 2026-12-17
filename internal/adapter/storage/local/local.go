// Package local stores objects in a directory of the server.
package local

import (
	"context"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/bornholm/lightness/internal/adapter/storage"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

// Kind is the name of this connector in a storage location.
const Kind = "local-server"

// Connector implements port.Connector on a directory.
type Connector struct {
	root string
}

// New opens a connector on root, creating the directory.
func New(root string) (*Connector, error) {
	if root == "" {
		return nil, errors.Wrap(port.ErrInvalid, "the local connector needs a root directory")
	}

	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	if err := os.MkdirAll(abs, 0o750); err != nil {
		return nil, errors.WithStack(err)
	}

	return &Connector{root: abs}, nil
}

func (c *Connector) path(key string) (string, error) {
	if err := storage.CheckKey(key); err != nil {
		return "", err
	}

	return filepath.Join(c.root, filepath.FromSlash(key)), nil
}

func notFound(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return errors.WithStack(port.ErrNotFound)
	}

	return errors.WithStack(err)
}

func (c *Connector) Read(_ context.Context, key string) (io.ReadCloser, error) {
	path, err := c.path(key)
	if err != nil {
		return nil, err
	}

	file, err := os.Open(path)
	if err != nil {
		return nil, notFound(err)
	}

	return file, nil
}

func (c *Connector) Stat(_ context.Context, key string) (int64, error) {
	path, err := c.path(key)
	if err != nil {
		return 0, err
	}

	info, err := os.Stat(path)
	if err != nil {
		return 0, notFound(err)
	}
	if info.IsDir() {
		return 0, errors.WithStack(port.ErrNotFound)
	}

	return info.Size(), nil
}

// WriteProvisional writes to a temporary file, syncs it, then renames it: a
// crash leaves either the previous object or the new one, never half of it.
func (c *Connector) WriteProvisional(_ context.Context, key string, content io.Reader) error {
	path, err := c.path(key)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return errors.WithStack(err)
	}

	tmp, err := os.CreateTemp(filepath.Dir(path), tempPrefix+"*")
	if err != nil {
		return errors.WithStack(err)
	}
	defer os.Remove(tmp.Name())

	if _, err := io.Copy(tmp, content); err != nil {
		tmp.Close()

		return errors.WithStack(err)
	}

	if err := tmp.Sync(); err != nil {
		tmp.Close()

		return errors.WithStack(err)
	}

	if err := tmp.Close(); err != nil {
		return errors.WithStack(err)
	}

	return errors.WithStack(os.Rename(tmp.Name(), path))
}

func (c *Connector) Commit(ctx context.Context, provisionalKey, key string) error {
	source, err := c.path(provisionalKey)
	if err != nil {
		return err
	}

	target, err := c.path(key)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
		return errors.WithStack(err)
	}

	err = os.Rename(source, target)
	if errors.Is(err, fs.ErrNotExist) {
		// Already committed by an earlier, interrupted attempt?
		if _, statErr := c.Stat(ctx, key); statErr == nil {
			return nil
		}

		return errors.WithStack(port.ErrNotFound)
	}

	return errors.WithStack(err)
}

func (c *Connector) Delete(_ context.Context, key string) error {
	path, err := c.path(key)
	if err != nil {
		return err
	}

	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errors.WithStack(err)
	}

	return nil
}

// tempPrefix starts the name of a file being written. It is not a name a
// person gives a file, and Scan leaves it out.
const tempPrefix = ".lightness-tmp-"

func (c *Connector) DeletePrefix(_ context.Context, prefix string) error {
	if err := storage.CheckPrefix(prefix); err != nil {
		return err
	}

	dir := filepath.Join(c.root, filepath.FromSlash(strings.TrimSuffix(prefix, "/")))

	// The prefix names what is under a directory: a file of that name is
	// not under it. Nor is a link, followed nowhere: the removal stays in
	// the root.
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) || (err == nil && !info.IsDir()) {
		return nil
	}

	return errors.WithStack(os.RemoveAll(dir))
}

func (c *Connector) List(ctx context.Context, prefix string) ([]string, error) {
	objects, err := c.Scan(ctx, prefix)
	if err != nil {
		return nil, err
	}

	keys := make([]string, 0, len(objects))
	for _, object := range objects {
		keys = append(keys, object.Key)
	}

	return keys, nil
}

func (c *Connector) Scan(_ context.Context, prefix string) ([]port.ObjectInfo, error) {
	if err := storage.CheckPrefix(prefix); err != nil {
		return nil, err
	}

	base := filepath.Join(c.root, filepath.FromSlash(strings.TrimSuffix(prefix, "/")))

	var objects []port.ObjectInfo

	err := filepath.WalkDir(base, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}

			return err
		}

		// A link or a device is not an object: following one would read
		// outside the root.
		if !entry.Type().IsRegular() || strings.HasPrefix(entry.Name(), tempPrefix) {
			return nil
		}

		rel, err := filepath.Rel(c.root, path)
		if err != nil {
			return err
		}

		info, err := entry.Info()
		if errors.Is(err, fs.ErrNotExist) {
			// Removed during the walk.
			return nil
		}
		if err != nil {
			return err
		}

		objects = append(objects, port.ObjectInfo{
			Key:  filepath.ToSlash(rel),
			Size: info.Size(),
			Tag:  strconv.FormatInt(info.ModTime().UnixNano(), 36) + "-" + strconv.FormatInt(info.Size(), 36),
		})

		return nil
	})
	if err != nil {
		return nil, errors.WithStack(err)
	}

	sort.Slice(objects, func(i, j int) bool { return objects[i].Key < objects[j].Key })

	return objects, nil
}

var _ port.Connector = &Connector{}

// Definition describes this connector to the factory.
func Definition() storage.Kind {
	return storage.Kind{
		Name:   Kind,
		Fields: []storage.Field{{Key: "root", Label: "Répertoire racine sur le serveur", Required: true}},
		// Never personal: it reads the disk of the server.
		Open: func(config map[string]string, _ *http.Client) (port.Connector, error) {
			return New(config["root"])
		},
	}
}
