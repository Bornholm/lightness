package backup

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"slices"
	"strings"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

var (
	// ErrNotEmpty is returned by Restore when the database already holds
	// data and the caller did not ask to replace it.
	ErrNotEmpty = errors.New("the database already holds data")
	// ErrInvalidArchive is returned for an archive that is not a lightness
	// backup, is damaged, or does not match what it declares.
	ErrInvalidArchive = errors.New("invalid backup archive")
)

// RestoreOptions tunes Restore.
type RestoreOptions struct {
	// Force replaces the content of a database that already holds data.
	// Every table is emptied first, sessions included.
	Force bool
}

// Restore loads an archive written by Export into store and writes its
// objects back into their storage locations, as the restored database
// configures them.
//
// The rows are loaded in one transaction, which commits only once every
// object the current revisions reference has been written, committed and
// found to match its digest. A failure leaves the database as it was; the
// objects already written stay in the connectors, where they are harmless
// (content addressed, and invisible without a manifest) and overwritten by
// the next attempt.
//
// The instance must be stopped: the transaction may hold the database for
// the whole restore.
func Restore(ctx context.Context, store port.BackupStore, factory port.ConnectorFactory, r io.Reader, opts RestoreOptions) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return errors.Wrap(ErrInvalidArchive, err.Error())
	}
	defer func() { _ = gz.Close() }()

	tr := tar.NewReader(gz)

	header, err := readHeader(tr)
	if err != nil {
		return err
	}

	if header.SchemaVersion != store.SchemaVersion() {
		return errors.Wrapf(ErrInvalidArchive, "the archive has schema version %d, this instance expects %d", header.SchemaVersion, store.SchemaVersion())
	}

	known := store.BackupTables()
	for _, table := range header.Tables {
		if !slices.Contains(known, table) {
			return errors.Wrapf(ErrInvalidArchive, "the archive holds an unknown table %q", table)
		}
	}

	// An export always lists every table. An archive that lists fewer was
	// cut or altered, and with Force it would empty the tables it leaves
	// out.
	for _, table := range known {
		if !slices.Contains(header.Tables, table) {
			return errors.Wrapf(ErrInvalidArchive, "the archive does not hold the table %q", table)
		}
	}

	err = store.LoadTables(ctx, opts.Force, func(loader port.TableLoader) error {
		restorer := &restorer{
			loader: loader, tables: header.Tables, refs: newReferences(),
			conns: &connectors{factory: factory, open: map[string]port.Connector{}},
		}
		restorer.conns.refs = restorer.refs

		return restorer.run(ctx, tr)
	})
	if errors.Is(err, port.ErrConflict) {
		return errors.WithStack(ErrNotEmpty)
	}

	return errors.WithStack(err)
}

func readHeader(tr *tar.Reader) (*Header, error) {
	entry, err := tr.Next()
	if err != nil {
		return nil, errors.Wrap(ErrInvalidArchive, err.Error())
	}
	if entry.Name != headerName {
		return nil, errors.Wrapf(ErrInvalidArchive, "the archive starts with %q instead of %q", entry.Name, headerName)
	}

	var header Header
	if err := json.NewDecoder(io.LimitReader(tr, 1<<20)).Decode(&header); err != nil {
		return nil, errors.Wrap(ErrInvalidArchive, err.Error())
	}

	if header.Format != Format || header.Version != FormatVersion {
		return nil, errors.Wrapf(ErrInvalidArchive, "unsupported archive %q version %d", header.Format, header.Version)
	}

	return &header, nil
}

type restorer struct {
	loader port.TableLoader
	tables []string
	refs   *references
	conns  *connectors

	// expected maps each active workspace to the digests its current
	// revision references and their sizes. It is built when the first
	// object entry arrives, once every row is known.
	expected map[string]map[string]int64
	restored map[string]map[string]bool
	// knowledge and deposited do the same for the files of the bases.
	knowledge map[string]map[string]int64
	deposited map[string]map[string]bool
}

func (r *restorer) run(ctx context.Context, tr *tar.Reader) error {
	for {
		entry, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return errors.Wrap(ErrInvalidArchive, err.Error())
		}

		if entry.Typeflag != tar.TypeReg {
			return errors.Wrapf(ErrInvalidArchive, "unexpected entry %q", entry.Name)
		}

		parts := strings.Split(entry.Name, "/")

		switch {
		case len(parts) == 3 && parts[0] == tablesDir:
			if r.expected != nil {
				return errors.Wrapf(ErrInvalidArchive, "table entry %q after the objects", entry.Name)
			}
			if !slices.Contains(r.tables, parts[1]) {
				return errors.Wrapf(ErrInvalidArchive, "entry %q of an undeclared table", entry.Name)
			}
			if err := r.loadTable(parts[1], tr); err != nil {
				return errors.Wrapf(err, "entry %q", entry.Name)
			}
		case len(parts) == 3 && parts[0] == objectsDir:
			if r.expected == nil {
				if err := r.expect(); err != nil {
					return err
				}
			}
			if err := r.restoreObject(ctx, parts[1], parts[2], entry.Size, tr); err != nil {
				return err
			}
		case len(parts) == 3 && parts[0] == knowledgeDir:
			if r.expected == nil {
				if err := r.expect(); err != nil {
					return err
				}
			}
			if err := r.restoreDeposit(ctx, parts[1], parts[2], entry.Size, tr); err != nil {
				return err
			}
		default:
			return errors.Wrapf(ErrInvalidArchive, "unexpected entry %q", entry.Name)
		}
	}

	if r.expected == nil {
		if err := r.expect(); err != nil {
			return err
		}
	}

	return r.finish(ctx)
}

func (r *restorer) loadTable(table string, content io.Reader) error {
	scanner := bufio.NewScanner(content)
	scanner.Buffer(make([]byte, 0, 64<<10), maxLineBytes)

	rows := make([]any, 0, batchSize)

	for scanner.Scan() {
		line := scanner.Bytes()
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}

		row, err := r.loader.NewRow(table)
		if err != nil {
			return errors.WithStack(err)
		}

		// Unknown fields mean the archive does not come from this schema
		// version after all: refuse rather than drop them.
		decoder := json.NewDecoder(bytes.NewReader(line))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(row); err != nil {
			return errors.Wrap(ErrInvalidArchive, err.Error())
		}

		r.refs.add(row)
		rows = append(rows, row)

		if len(rows) == batchSize {
			if err := r.loader.Insert(table, rows); err != nil {
				return errors.WithStack(err)
			}
			rows = rows[:0]
		}
	}
	if err := scanner.Err(); err != nil {
		return errors.Wrap(ErrInvalidArchive, err.Error())
	}

	return errors.WithStack(r.loader.Insert(table, rows))
}

func (r *restorer) expect() error {
	r.expected = map[string]map[string]int64{}
	r.restored = map[string]map[string]bool{}

	for _, workspace := range r.refs.sortedWorkspaces() {
		objects, err := r.refs.objects(workspace)
		if err != nil {
			return errors.Wrap(ErrInvalidArchive, err.Error())
		}

		digests := make(map[string]int64, len(objects))
		for _, o := range objects {
			digests[o.sha] = o.size
		}

		r.expected[workspace.ID] = digests
		r.restored[workspace.ID] = map[string]bool{}
	}

	r.knowledge = map[string]map[string]int64{}
	r.deposited = map[string]map[string]bool{}

	for _, base := range r.refs.sortedBases() {
		digests := map[string]int64{}
		for _, o := range r.refs.knowledgeObjects(base) {
			digests[o.sha] = o.size
		}

		r.knowledge[base.ID] = digests
		r.deposited[base.ID] = map[string]bool{}
	}

	return nil
}

// restoreDeposit writes one deposited file of a knowledge base back, as
// restoreObject does for a workspace.
func (r *restorer) restoreDeposit(ctx context.Context, baseID, sha string, size int64, content io.Reader) error {
	expectedSize, ok := r.knowledge[baseID][sha]
	if !ok {
		return errors.Wrapf(ErrInvalidArchive, "knowledge base %s: object %s is not one of its documents", baseID, sha)
	}
	if r.deposited[baseID][sha] {
		return errors.Wrapf(ErrInvalidArchive, "knowledge base %s: object %s appears twice", baseID, sha)
	}
	if size != expectedSize {
		return errors.Wrapf(ErrInvalidArchive, "knowledge base %s: object %s has %d bytes, its document says %d", baseID, sha, size, expectedSize)
	}

	connector, err := r.conns.base(ctx, r.refs.bases[baseID])
	if err != nil {
		return err
	}

	hash := sha256.New()
	staging := knowledgeStagingKey(baseID, sha)

	if err := connector.WriteProvisional(ctx, staging, io.TeeReader(content, hash)); err != nil {
		return errors.Wrapf(err, "knowledge base %s: write object %s", baseID, sha)
	}

	if hex.EncodeToString(hash.Sum(nil)) != sha {
		if err := connector.Delete(ctx, staging); err != nil {
			return errors.Wrapf(err, "knowledge base %s: remove corrupt object %s", baseID, sha)
		}

		return errors.Wrapf(ErrInvalidArchive, "knowledge base %s: object %s does not match its digest", baseID, sha)
	}

	if err := connector.Commit(ctx, staging, knowledgeObjectKey(baseID, sha)); err != nil {
		return errors.Wrapf(err, "knowledge base %s: commit object %s", baseID, sha)
	}

	r.deposited[baseID][sha] = true

	return nil
}

// restoreObject writes one object to the staging area of its workspace,
// hashing it on the way, and makes it final only when the digest matches.
func (r *restorer) restoreObject(ctx context.Context, workspaceID, sha string, size int64, content io.Reader) error {
	expectedSize, ok := r.expected[workspaceID][sha]
	if !ok {
		return errors.Wrapf(ErrInvalidArchive, "workspace %s: object %s is not referenced by its current revision", workspaceID, sha)
	}
	if r.restored[workspaceID][sha] {
		return errors.Wrapf(ErrInvalidArchive, "workspace %s: object %s appears twice", workspaceID, sha)
	}
	if size != expectedSize {
		return errors.Wrapf(ErrInvalidArchive, "workspace %s: object %s has %d bytes, its manifest says %d", workspaceID, sha, size, expectedSize)
	}

	workspace := r.refs.workspaces[workspaceID]

	connector, err := r.conns.get(ctx, workspace)
	if err != nil {
		return err
	}

	hash := sha256.New()
	staging := workspace.StagingKey(sha)

	if err := connector.WriteProvisional(ctx, staging, io.TeeReader(content, hash)); err != nil {
		return errors.Wrapf(err, "workspace %s: write object %s", workspaceID, sha)
	}

	if hex.EncodeToString(hash.Sum(nil)) != sha {
		if err := connector.Delete(ctx, staging); err != nil {
			return errors.Wrapf(err, "workspace %s: remove corrupt object %s", workspaceID, sha)
		}

		return errors.Wrapf(ErrInvalidArchive, "workspace %s: object %s does not match its digest", workspaceID, sha)
	}

	if err := connector.Commit(ctx, staging, workspace.ObjectKey(sha)); err != nil {
		return errors.Wrapf(err, "workspace %s: commit object %s", workspaceID, sha)
	}

	r.restored[workspaceID][sha] = true

	return nil
}

// finish checks every referenced object came with the archive, then writes
// the copy of each current manifest next to the objects, as a publication
// does, so the connector alone can tell what the revision was.
func (r *restorer) finish(ctx context.Context) error {
	for _, workspace := range r.refs.sortedWorkspaces() {
		objects, err := r.refs.objects(workspace)
		if err != nil {
			return errors.Wrap(ErrInvalidArchive, err.Error())
		}

		for _, o := range objects {
			if !r.restored[workspace.ID][o.sha] && !o.optional {
				return errors.Wrapf(ErrInvalidArchive, "workspace %s: file %q (object %s) is missing from the archive", workspace.ID, o.path, o.sha)
			}
		}

		// The files of a personal location never left the service of the
		// user, and its copy of the manifest with them.
		if workspace.Revision == 0 || r.refs.personal(workspace) {
			continue
		}

		if err := r.writeManifest(ctx, workspace); err != nil {
			return errors.Wrapf(err, "workspace %s: write the manifest of revision %d", workspace.ID, workspace.Revision)
		}
	}

	for _, base := range r.refs.sortedBases() {
		for _, o := range r.refs.knowledgeObjects(base) {
			if !r.deposited[base.ID][o.sha] {
				return errors.Wrapf(ErrInvalidArchive, "knowledge base %s: file %q (object %s) is missing from the archive", base.ID, o.path, o.sha)
			}
		}
	}

	return nil
}

func (r *restorer) writeManifest(ctx context.Context, workspace model.Workspace) error {
	connector, err := r.conns.get(ctx, workspace)
	if err != nil {
		return err
	}

	encoded, err := json.Marshal(r.refs.manifests[workspace.ID])
	if err != nil {
		return errors.WithStack(err)
	}

	key := workspace.RevisionKey(workspace.Revision)
	if err := connector.WriteProvisional(ctx, key+".tmp", bytes.NewReader(encoded)); err != nil {
		return errors.WithStack(err)
	}

	return errors.WithStack(connector.Commit(ctx, key+".tmp", key))
}
