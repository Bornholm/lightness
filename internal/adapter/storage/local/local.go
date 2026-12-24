// Package local stores objects in a directory of the server.
package local

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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

// NewReader opens root for reading. Unlike New, it does not create it: each
// read fails while the directory is missing.
func NewReader(root string) (port.Reader, error) {
	if !filepath.IsAbs(root) {
		return nil, errors.Wrap(port.ErrInvalid, "a directory to read is given by its absolute path")
	}

	return &Connector{root: filepath.Clean(root)}, nil
}

// open confines what follows to the root: a link that leads out of it, at
// any depth, fails instead of being followed.
func (c *Connector) open() (*os.Root, error) {
	root, err := os.OpenRoot(c.root)

	return root, errors.WithStack(err)
}

// name is the path of a key under the root.
func name(key string) (string, error) {
	if err := storage.CheckKey(key); err != nil {
		return "", err
	}

	return filepath.FromSlash(key), nil
}

func notFound(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return errors.WithStack(port.ErrNotFound)
	}

	return errors.WithStack(err)
}

func (c *Connector) Read(_ context.Context, key string) (io.ReadCloser, error) {
	path, err := name(key)
	if err != nil {
		return nil, err
	}

	root, err := c.open()
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()

	// Opening a pipe would wait for somebody to write to it.
	info, err := root.Stat(path)
	if err != nil {
		return nil, notFound(err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.WithStack(port.ErrNotFound)
	}

	// The file stays open once the root is closed.
	file, err := root.Open(path)
	if err != nil {
		return nil, notFound(err)
	}

	return file, nil
}

func (c *Connector) Stat(_ context.Context, key string) (int64, error) {
	path, err := name(key)
	if err != nil {
		return 0, err
	}

	root, err := c.open()
	if err != nil {
		return 0, err
	}
	defer func() { _ = root.Close() }()

	info, err := root.Stat(path)
	if err != nil {
		return 0, notFound(err)
	}
	if info.IsDir() {
		return 0, errors.WithStack(port.ErrNotFound)
	}

	return info.Size(), nil
}

// tempPrefix starts the name of a file being written. It holds a backslash,
// which no key holds: no file of a workspace bears it, and Scan leaves it
// out.
const tempPrefix = ".lightness\\tmp-"

// WriteProvisional writes to a temporary file, syncs it, then renames it: a
// crash leaves either the previous object or the new one, never half of it.
func (c *Connector) WriteProvisional(_ context.Context, key string, content io.Reader) error {
	path, err := name(key)
	if err != nil {
		return err
	}

	root, err := c.open()
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	dir := filepath.Dir(path)
	if err := root.MkdirAll(dir, 0o750); err != nil {
		return errors.WithStack(err)
	}

	tmp, tmpName, err := createTemp(root, dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Remove(tmpName) }()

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

	return errors.WithStack(root.Rename(tmpName, path))
}

// createTemp creates a new file of a free name in dir, under the root.
func createTemp(root *os.Root, dir string) (*os.File, string, error) {
	for range 100 {
		var random [8]byte
		if _, err := rand.Read(random[:]); err != nil {
			return nil, "", errors.WithStack(err)
		}

		tmpName := filepath.Join(dir, tempPrefix+hex.EncodeToString(random[:]))

		file, err := root.OpenFile(tmpName, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return nil, "", errors.WithStack(err)
		}

		return file, tmpName, nil
	}

	return nil, "", errors.New("no free name for a temporary file")
}

func (c *Connector) Commit(ctx context.Context, provisionalKey, key string) error {
	source, err := name(provisionalKey)
	if err != nil {
		return err
	}

	target, err := name(key)
	if err != nil {
		return err
	}

	root, err := c.open()
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	if err := root.MkdirAll(filepath.Dir(target), 0o750); err != nil {
		return errors.WithStack(err)
	}

	err = root.Rename(source, target)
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
	path, err := name(key)
	if err != nil {
		return err
	}

	root, err := c.open()
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	if err := root.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errors.WithStack(err)
	}

	return nil
}

func (c *Connector) DeletePrefix(_ context.Context, prefix string) error {
	if err := storage.CheckPrefix(prefix); err != nil {
		return err
	}

	dir := filepath.FromSlash(strings.TrimSuffix(prefix, "/"))

	root, err := c.open()
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	// The prefix names what is under a directory: a file of that name is
	// not under it, nor is a link.
	info, err := root.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) || (err == nil && !info.IsDir()) {
		return nil
	}

	return errors.WithStack(root.RemoveAll(dir))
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

func (c *Connector) Scan(ctx context.Context, prefix string) ([]port.ObjectInfo, error) {
	if err := storage.CheckScanPrefix(prefix); err != nil {
		return nil, err
	}

	return c.walk(ctx, strings.TrimSuffix(prefix, "/"), func(string) bool { return true })
}

// Walk implements port.Walker.
func (c *Connector) Walk(ctx context.Context, enter func(dir string) bool) ([]port.ObjectInfo, error) {
	return c.walk(ctx, "", enter)
}

func (c *Connector) walk(ctx context.Context, base string, enter func(dir string) bool) ([]port.ObjectInfo, error) {
	if base == "" {
		base = "."
	}

	root, err := c.open()
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()

	// What the prefix names is a directory of its own: a link there, even
	// to a directory of the root, is followed by nothing.
	if info, err := root.Lstat(filepath.FromSlash(base)); errors.Is(err, fs.ErrNotExist) || (err == nil && !info.IsDir()) {
		return nil, nil
	} else if err != nil {
		return nil, errors.WithStack(err)
	}

	var objects []port.ObjectInfo

	err = fs.WalkDir(root.FS(), base, func(path string, entry fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Before the error: a directory left out may well be unreadable.
		if path != base && entry != nil && entry.IsDir() && !enter(path) {
			return fs.SkipDir
		}
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}

			return err
		}

		// What the prefix names is a directory: a file of that name is not
		// under it. A link or a device is not an object.
		if path == base || !entry.Type().IsRegular() || strings.HasPrefix(entry.Name(), tempPrefix) {
			return nil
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
			Key:  path,
			Size: info.Size(),
			Tag:  strconv.FormatInt(info.ModTime().UnixNano(), 36) + "-" + strconv.FormatInt(info.Size(), 36),
		})

		return nil
	})
	if err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return nil, errors.WithStack(err)
	}

	sort.Slice(objects, func(i, j int) bool { return objects[i].Key < objects[j].Key })

	return objects, errors.WithStack(err)
}

var (
	_ port.Connector = &Connector{}
	_ port.Walker    = &Connector{}
)

// Definition describes this connector to the factory.
func Definition() storage.Kind {
	return storage.Kind{
		Name:   Kind,
		Fields: []storage.Field{{Key: "root", Label: "Répertoire racine sur le serveur", ReadLabel: "Répertoire à lire sur le serveur", Required: true}},
		// Never personal: it reads the disk of the server.
		Open: func(config map[string]string, _ *http.Client) (port.Connector, error) {
			return New(config["root"])
		},
		OpenReader: func(config map[string]string) (port.Reader, error) {
			return NewReader(config["root"])
		},
	}
}
