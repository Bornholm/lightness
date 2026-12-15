// Package backup exports, restores and verifies a lightness instance: its
// database and the objects the current revisions of its workspaces
// reference (STO-05).
//
// An archive is a gzip-compressed tar stream with, in this order:
//
//   - header.json: the format name, the format version, the creation date,
//     the schema version of the store and the list of dumped tables;
//   - tables/<table>/<batch>.jsonl: the rows of each table, one JSON object
//     per line, one entry per batch so that neither side holds a whole
//     table in memory (a tar entry needs its size before its content);
//   - objects/<workspace>/<sha256>: each object the current revision of an
//     active workspace references, once per workspace and digest, and the
//     pictures the tool results of its conversation show, when their
//     object is still there.
//
// Objects of staging areas, of older revisions and of workspaces that are
// not active are left out: the database keeps their rows, but nothing
// visible depends on their content. Rows are exported as the store holds
// them: the LLM tokens of users and the secrets of personal storage
// locations stay encrypted with the instance key, which is never part of an
// archive. The store leaves sessions out, so a restore
// signs everybody out.
package backup

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"sort"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

const (
	// Format names the archive kind in its header.
	Format = "lightness-backup"
	// FormatVersion changes when the layout of the archive changes.
	FormatVersion = 1

	headerName   = "header.json"
	tablesDir    = "tables"
	objectsDir   = "objects"
	batchSize    = 500
	modeEntry    = 0o600
	maxLineBytes = 64 << 20
)

// Header is the first entry of an archive.
type Header struct {
	Format        string    `json:"format"`
	Version       int       `json:"version"`
	CreatedAt     time.Time `json:"created_at"`
	SchemaVersion int       `json:"schema_version"`
	Tables        []string  `json:"tables"`
}

// The key layout mirrors the one of service.Workspaces, which owns it: an
// object is addressed by its digest under the namespace of its workspace.
func objectKey(workspaceID, sha string) string {
	return "ws/" + workspaceID + "/objects/" + sha
}

func stagingKey(workspaceID, sha string) string {
	return "ws/" + workspaceID + "/staging/" + sha
}

func revisionKey(workspaceID string, number int) string {
	return fmt.Sprintf("ws/%s/revisions/%d.json", workspaceID, number)
}

// references gathers, from the rows of a dump, what the objects of an
// archive depend on: the storage locations, the active workspaces and the
// manifests of their current revisions. It does not rely on the order of
// the tables: a revision met before its workspace waits in pending.
type references struct {
	locations  map[string]model.StorageLocation
	workspaces map[string]model.Workspace
	manifests  map[string]model.Manifest
	seen       map[string]bool
	pending    map[string]map[int]model.Manifest
	// images are the pictures the messages of each workspace show: the
	// model is sent them by their digest, whatever the current revision.
	images map[string]map[string]object
}

func newReferences() *references {
	return &references{
		locations:  map[string]model.StorageLocation{},
		workspaces: map[string]model.Workspace{},
		manifests:  map[string]model.Manifest{},
		seen:       map[string]bool{},
		pending:    map[string]map[int]model.Manifest{},
		images:     map[string]map[string]object{},
	}
}

func (r *references) add(row any) {
	switch row := row.(type) {
	case *model.StorageLocation:
		r.locations[row.ID] = *row
	case *model.Workspace:
		r.seen[row.ID] = true
		if row.Status == model.WorkspaceActive {
			r.workspaces[row.ID] = *row
			if manifest, ok := r.pending[row.ID][row.Revision]; ok {
				r.manifests[row.ID] = manifest
			}
		}
		delete(r.pending, row.ID)
	case *model.Message:
		for _, image := range row.Images {
			if image.Size <= 0 || image.SHA256 == "" {
				continue
			}

			if r.images[row.WorkspaceID] == nil {
				r.images[row.WorkspaceID] = map[string]object{}
			}

			r.images[row.WorkspaceID][image.SHA256] = object{sha: image.SHA256, size: image.Size, path: image.Path, optional: true}
		}
	case *model.Revision:
		if !r.seen[row.WorkspaceID] {
			if r.pending[row.WorkspaceID] == nil {
				r.pending[row.WorkspaceID] = map[int]model.Manifest{}
			}
			r.pending[row.WorkspaceID][row.Number] = row.Manifest
		} else if workspace, ok := r.workspaces[row.WorkspaceID]; ok && workspace.Revision == row.Number {
			r.manifests[row.WorkspaceID] = row.Manifest
		}
	}
}

// object is one content to carry, with the first path that references it
// for the error messages.
type object struct {
	sha  string
	size int64
	path string
	// optional is a picture of a message: a backup leaves it out when its
	// object is gone, and a restore does not require it.
	optional bool
}

// personal tells whether the files of a workspace are on the storage
// service of its user. The archive leaves them there: it holds the row of
// the location, with its secrets still sealed, and no file. A backup must
// not depend on a service the operator does not run, and that any user
// could make unreachable.
func (r *references) personal(workspace model.Workspace) bool {
	location, ok := r.locations[workspace.StorageID]

	return ok && location.Personal()
}

// Skipped is a workspace whose files are not in the archive, because they
// are on the personal storage location of its owner.
type Skipped struct {
	WorkspaceID string
	StorageID   string
	StorageName string
}

// objects returns the distinct contents the current revision of an active
// workspace references, sorted by digest. It fails when the dump lacks that
// revision.
func (r *references) objects(workspace model.Workspace) ([]object, error) {
	if workspace.Revision == 0 || r.personal(workspace) {
		return nil, nil
	}

	manifest, ok := r.manifests[workspace.ID]
	if !ok {
		return nil, errors.Errorf("workspace %s: revision %d is missing from the database", workspace.ID, workspace.Revision)
	}

	paths := make([]string, 0, len(manifest))
	for p := range manifest {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	byDigest := map[string]object{}
	for _, p := range paths {
		entry := manifest[p]
		if entry.Dir {
			continue
		}
		if _, ok := byDigest[entry.SHA256]; !ok {
			byDigest[entry.SHA256] = object{sha: entry.SHA256, size: entry.Size, path: p}
		}
	}

	for sha, o := range r.images[workspace.ID] {
		if _, ok := byDigest[sha]; !ok {
			byDigest[sha] = o
		}
	}

	objects := make([]object, 0, len(byDigest))
	for _, o := range byDigest {
		objects = append(objects, o)
	}
	sort.Slice(objects, func(i, j int) bool { return objects[i].sha < objects[j].sha })

	return objects, nil
}

// sortedWorkspaces returns the active workspaces in a stable order.
func (r *references) sortedWorkspaces() []model.Workspace {
	workspaces := make([]model.Workspace, 0, len(r.workspaces))
	for _, workspace := range r.workspaces {
		workspaces = append(workspaces, workspace)
	}
	sort.Slice(workspaces, func(i, j int) bool { return workspaces[i].ID < workspaces[j].ID })

	return workspaces
}

// connectors opens each storage location once.
type connectors struct {
	factory port.ConnectorFactory
	refs    *references
	open    map[string]port.Connector
}

func (c *connectors) get(ctx context.Context, workspace model.Workspace) (port.Connector, error) {
	location, ok := c.refs.locations[workspace.StorageID]
	if !ok {
		return nil, errors.Errorf("workspace %s: storage location %s is missing from the database", workspace.ID, workspace.StorageID)
	}

	// A personal location serves the workspaces of its owner only.
	if location.Personal() && location.OwnerID != workspace.OwnerID {
		return nil, errors.Errorf("workspace %s: storage location %s belongs to another user", workspace.ID, workspace.StorageID)
	}

	if connector, ok := c.open[workspace.StorageID]; ok {
		return connector, nil
	}

	connector, err := c.factory.Open(ctx, &location)
	if err != nil {
		return nil, errors.Wrapf(err, "workspace %s: open storage location %q", workspace.ID, location.Name)
	}

	c.open[workspace.StorageID] = connector

	return connector, nil
}

// Export writes an archive of the instance to w. It fails, naming the
// workspace and the path, as soon as a referenced object cannot be read or
// does not match its manifest entry: an archive that could not be restored
// is worse than no archive.
//
// The files of a workspace on a personal storage location stay out of the
// archive: Export returns those workspaces and never opens their location.
//
// The tables are read first, then the objects. The rows of a table are not
// read in one snapshot with the others; a revision is only referenced once
// it is published, and published objects never change, so the objects of
// the dumped revisions are still there when they are read, unless the
// workspace is deleted meanwhile, in which case the export fails.
func Export(ctx context.Context, store port.BackupStore, factory port.ConnectorFactory, w io.Writer) ([]Skipped, error) {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	now := time.Now().UTC()

	tables := store.BackupTables()

	header, err := json.Marshal(Header{
		Format: Format, Version: FormatVersion, CreatedAt: now,
		SchemaVersion: store.SchemaVersion(), Tables: tables,
	})
	if err != nil {
		return nil, errors.WithStack(err)
	}

	if err := writeEntry(tw, headerName, header, now); err != nil {
		return nil, err
	}

	refs := newReferences()

	for _, table := range tables {
		seq := 0

		err := store.DumpTable(ctx, table, batchSize, func(rows []any) error {
			seq++

			var buf []byte
			for _, row := range rows {
				line, err := json.Marshal(row)
				if err != nil {
					return errors.WithStack(err)
				}

				buf = append(buf, line...)
				buf = append(buf, '\n')

				refs.add(row)
			}

			return writeEntry(tw, fmt.Sprintf("%s/%s/%08d.jsonl", tablesDir, table, seq), buf, now)
		})
		if err != nil {
			return nil, errors.Wrapf(err, "dump table %q", table)
		}
	}

	conns := &connectors{factory: factory, refs: refs, open: map[string]port.Connector{}}

	var skipped []Skipped

	for _, workspace := range refs.sortedWorkspaces() {
		if refs.personal(workspace) {
			skipped = append(skipped, Skipped{
				WorkspaceID: workspace.ID, StorageID: workspace.StorageID, StorageName: refs.locations[workspace.StorageID].Name,
			})

			continue
		}

		objects, err := refs.objects(workspace)
		if err != nil {
			return nil, err
		}
		if len(objects) == 0 {
			continue
		}

		connector, err := conns.get(ctx, workspace)
		if err != nil {
			return nil, err
		}

		for _, o := range objects {
			if o.optional {
				// Checked first: a picture whose object is gone is left out
				// before anything of it is written.
				if size, err := connector.Stat(ctx, objectKey(workspace.ID, o.sha)); err != nil || size != o.size {
					continue
				}
			}

			if err := exportObject(ctx, tw, connector, workspace.ID, o, now); err != nil {
				return nil, errors.Wrapf(err, "workspace %s: file %q (object %s)", workspace.ID, o.path, o.sha)
			}
		}
	}

	if err := tw.Close(); err != nil {
		return nil, errors.WithStack(err)
	}

	return skipped, errors.WithStack(gz.Close())
}

func writeEntry(tw *tar.Writer, name string, content []byte, at time.Time) error {
	err := tw.WriteHeader(&tar.Header{
		Typeflag: tar.TypeReg, Name: name, Size: int64(len(content)), Mode: modeEntry, ModTime: at,
	})
	if err != nil {
		return errors.WithStack(err)
	}

	_, err = tw.Write(content)

	return errors.WithStack(err)
}

// exportObject streams one object into the archive, checking its size and
// digest on the way. The size comes from the manifest, since the tar header
// precedes the content.
func exportObject(ctx context.Context, tw *tar.Writer, connector port.Connector, workspaceID string, o object, at time.Time) error {
	reader, err := connector.Read(ctx, objectKey(workspaceID, o.sha))
	if err != nil {
		return errors.WithStack(err)
	}
	defer reader.Close()

	err = tw.WriteHeader(&tar.Header{
		Typeflag: tar.TypeReg, Name: path.Join(objectsDir, workspaceID, o.sha), Size: o.size, Mode: modeEntry, ModTime: at,
	})
	if err != nil {
		return errors.WithStack(err)
	}

	hash := sha256.New()

	if _, err := io.CopyN(tw, io.TeeReader(reader, hash), o.size); err != nil {
		if errors.Is(err, io.EOF) {
			return errors.New("the object is shorter than its manifest entry")
		}

		return errors.WithStack(err)
	}

	var extra [1]byte
	if n, _ := io.ReadFull(reader, extra[:]); n > 0 {
		return errors.New("the object is longer than its manifest entry")
	}

	if hex.EncodeToString(hash.Sum(nil)) != o.sha {
		return errors.New("the object does not match its digest")
	}

	return nil
}
