package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"path"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/policy"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/google/uuid"
	"github.com/pkg/errors"
)

// CommitCode names why a batch was refused.
type CommitCode string

const (
	CommitLeaseLost        CommitCode = "lease_lost"
	CommitRevisionConflict CommitCode = "revision_conflict"
	CommitStaleRead        CommitCode = "stale_read"
	CommitQuota            CommitCode = "quota_exceeded"
	CommitInvalidPath      CommitCode = "invalid_path"
	CommitMissingBlob      CommitCode = "missing_blob"
	CommitInvalid          CommitCode = "invalid_batch"
)

// CommitError is a refused batch. Nothing of it was published.
type CommitError struct {
	Code CommitCode
	// Path is the file at fault, when there is one.
	Path string
	// Limit names the limit that was hit, for quota errors.
	Limit string
}

func (e *CommitError) Error() string {
	return fmt.Sprintf("batch refused: %s %s %s", e.Code, e.Path, e.Limit)
}

// UnavailableError means the storage location of a workspace cannot be used
// right now: disabled, or its backend does not answer.
type UnavailableError struct {
	Reason string
}

// ReasonAccount is the reason of a location whose owner must link their account
// again.
const ReasonAccount = "account"

func (e *UnavailableError) Error() string { return "storage unavailable: " + e.Reason }

// DependencyError means a template needs something that is missing or not
// allowed, and says what.
type DependencyError struct {
	Kind model.ResourceKind
	ID   string
}

func (e *DependencyError) Error() string {
	return fmt.Sprintf("missing required dependency %s %s", e.Kind, e.ID)
}

// DependencyChecker tells whether a resource exists and works, policies
// aside.
type DependencyChecker func(ctx context.Context, principal *Principal, id string) (bool, error)

// DefaultLeaseTTL is how long a write lease survives without a sign of life
// from its holder.
const DefaultLeaseTTL = 2 * time.Minute

// Workspaces creates workspaces and publishes their revisions.
type Workspaces struct {
	Store      port.WorkspaceStore
	Connectors port.ConnectorFactory
	// Dependencies says, per kind, whether a resource a template names is
	// available. A kind without a checker is never available.
	Dependencies map[model.ResourceKind]DependencyChecker
	LeaseTTL     time.Duration
	// OnDelete removes what else belongs to a workspace, its conversation
	// first of all, once the workspace is hidden.
	OnDelete func(ctx context.Context, workspaceID string) error
	// Onboarding records the first steps of the users. It may be nil.
	Onboarding *Onboarding
	Now        func() time.Time

	folders folderRunner
}

func (w *Workspaces) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}

	return time.Now()
}

func (w *Workspaces) leaseTTL() time.Duration {
	if w.LeaseTTL > 0 {
		return w.LeaseTTL
	}

	return DefaultLeaseTTL
}

// NormalizePath validates a workspace path. Paths are relative to the
// workspace root, slash-separated and already clean: anything that would
// need cleaning, or that leaves the root, is refused instead of fixed.
func NormalizePath(p string) (string, error) {
	invalid := &CommitError{Code: CommitInvalidPath, Path: p}

	if p == "" || len(p) > 1024 || !utf8.ValidString(p) || strings.HasPrefix(p, "/") || path.Clean(p) != p {
		return "", invalid
	}

	for _, segment := range strings.Split(p, "/") {
		if segment == "" || segment == "." || segment == ".." || len(segment) > 255 {
			return "", invalid
		}

		for _, c := range segment {
			if c < 0x20 || c == 0x7f || c == '\\' {
				return "", invalid
			}
		}
	}

	return p, nil
}

// maxKeyBytes is the longest key a connector takes.
const maxKeyBytes = 1024

func validSHA(sha string) bool {
	if len(sha) != sha256.Size*2 {
		return false
	}

	_, err := hex.DecodeString(sha)

	return err == nil && strings.ToLower(sha) == sha
}

// Get returns a workspace its owner may open. A workspace of somebody else
// and a workspace that does not exist give the same ErrNotFound.
func (w *Workspaces) Get(ctx context.Context, principal *Principal, id string) (*model.Workspace, error) {
	workspace, err := w.Store.GetWorkspace(ctx, id)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	if workspace.OwnerID != principal.User.ID || workspace.Status != model.WorkspaceActive {
		return nil, errors.WithStack(port.ErrNotFound)
	}

	// A location withdrawn from the role closes the workspaces on it for
	// future operations. The files stay where they are. The same goes for
	// a personal location when the role loses the right to them.
	if err := w.RequireStorage(ctx, principal, workspace.StorageID); err != nil {
		return nil, err
	}

	return workspace, nil
}

// RequireStorage checks that the principal may use a storage location. An
// administered location goes by its identifier in the policies. A personal
// location goes by the right to use personal locations, and only for its
// owner: for anybody else, it is answered exactly like a location that does
// not exist.
func (w *Workspaces) RequireStorage(ctx context.Context, principal *Principal, storageID string) error {
	location, err := w.Store.GetStorage(ctx, storageID)
	if err != nil && !errors.Is(err, port.ErrNotFound) {
		return errors.WithStack(err)
	}

	if err == nil && location.Personal() {
		if location.OwnerID != principal.User.ID {
			// What a missing location gives: the policy refuses the
			// identifier, or the connector finds nothing.
			if err := principal.Require(model.ResourceStorage, storageID); err != nil {
				return errors.WithStack(err)
			}

			return errors.WithStack(&UnavailableError{Reason: "removed"})
		}

		return errors.WithStack(principal.Require(model.ResourceStorage, model.PersonalStorages))
	}

	return errors.WithStack(principal.Require(model.ResourceStorage, storageID))
}

// List returns the workspaces of the principal.
func (w *Workspaces) List(ctx context.Context, principal *Principal) ([]model.Workspace, error) {
	workspaces, err := w.Store.ListWorkspaces(ctx, principal.User.ID)

	return workspaces, errors.WithStack(err)
}

// Restriction returns the template restriction of a workspace as the policy
// engine reads it.
func Restriction(workspace *model.Workspace) policy.Restriction {
	if len(workspace.Restriction) == 0 {
		return nil
	}

	return policy.Restriction(workspace.Restriction)
}

// connector opens the location of a workspace of ownerID. A personal
// location of somebody else is not there for this workspace.
func (w *Workspaces) connector(ctx context.Context, storageID, ownerID string) (port.Connector, *model.StorageLocation, error) {
	location, err := w.Store.GetStorage(ctx, storageID)
	if errors.Is(err, port.ErrNotFound) {
		return nil, nil, errors.WithStack(&UnavailableError{Reason: "removed"})
	}
	if err != nil {
		return nil, nil, errors.WithStack(err)
	}

	if location.Personal() && location.OwnerID != ownerID {
		return nil, nil, errors.WithStack(&UnavailableError{Reason: "removed"})
	}

	if !location.Enabled {
		return nil, nil, errors.WithStack(&UnavailableError{Reason: "disabled"})
	}

	connector, err := w.Connectors.Open(ctx, location)

	switch {
	case errors.Is(err, port.ErrNoEncryptionKey):
		return nil, nil, errors.WithStack(&UnavailableError{Reason: "no_encryption_key"})
	case errors.Is(err, port.ErrUnsealFailed):
		return nil, nil, errors.WithStack(&UnavailableError{Reason: "unreadable_secrets"})
	case errors.Is(err, port.ErrAccountNotLinked):
		return nil, nil, errors.WithStack(&UnavailableError{Reason: ReasonAccount})
	case err != nil:
		return nil, nil, errors.WithStack(err)
	}

	return connector, location, nil
}

// Manifest returns the published files of a workspace.
func (w *Workspaces) Manifest(ctx context.Context, workspace *model.Workspace) (model.Manifest, error) {
	if workspace.Revision == 0 {
		return model.Manifest{}, nil
	}

	revision, err := w.Store.GetRevision(ctx, workspace.ID, workspace.Revision)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	if revision.Manifest == nil {
		return model.Manifest{}, nil
	}

	return revision.Manifest, nil
}

// PutBlob stores a content provisionally, under the digest the caller
// announces. The digest is computed while the content streams in; a content
// that does not match is removed and refused. Nothing is visible until a
// batch references it.
func (w *Workspaces) PutBlob(ctx context.Context, principal *Principal, workspaceID, sha string, content io.Reader) error {
	workspace, err := w.Get(ctx, principal, workspaceID)
	if err != nil {
		return err
	}

	return w.putBlob(ctx, workspace, sha, content, principal.Policies.Limits().MaxFileBytes)
}

func (w *Workspaces) putBlob(ctx context.Context, workspace *model.Workspace, sha string, content io.Reader, maxBytes int64) error {
	if !validSHA(sha) {
		return errors.WithStack(&CommitError{Code: CommitInvalid})
	}

	connector, _, err := w.connector(ctx, workspace.StorageID, workspace.OwnerID)
	if err != nil {
		return err
	}

	hash := sha256.New()
	limited := &io.LimitedReader{R: content, N: maxBytes + 1}

	key := workspace.StagingKey(sha)

	if err := connector.WriteProvisional(ctx, key, io.TeeReader(limited, hash)); err != nil {
		return errors.WithStack(err)
	}

	if limited.N <= 0 {
		_ = connector.Delete(ctx, key)

		return errors.WithStack(&CommitError{Code: CommitQuota, Limit: "max_file_bytes"})
	}

	if hex.EncodeToString(hash.Sum(nil)) != sha {
		_ = connector.Delete(ctx, key)

		return errors.WithStack(&CommitError{Code: CommitMissingBlob})
	}

	return nil
}

// OpenBlob opens a content of the published revision. A digest the current
// manifest does not reference is not served, even when the object exists.
func (w *Workspaces) OpenBlob(ctx context.Context, principal *Principal, workspaceID, sha string) (io.ReadCloser, int64, error) {
	workspace, err := w.Get(ctx, principal, workspaceID)
	if err != nil {
		return nil, 0, err
	}

	manifest, err := w.Manifest(ctx, workspace)
	if err != nil {
		return nil, 0, err
	}

	var size int64 = -1

	for _, entry := range manifest {
		if entry.SHA256 == sha && !entry.Dir {
			size = entry.Size
			break
		}
	}
	pending := false
	if size < 0 {
		// A content a synchronisation handed to the browser, which it
		// publishes next.
		if pending, err = w.handedBySync(ctx, workspace.ID, sha); err != nil {
			return nil, 0, err
		}
		if !pending {
			return nil, 0, errors.WithStack(port.ErrNotFound)
		}
	}

	connector, _, err := w.connector(ctx, workspace.StorageID, workspace.OwnerID)
	if err != nil {
		return nil, 0, err
	}

	if pending {
		if size, err = connector.Stat(ctx, workspace.ObjectKey(sha)); err != nil {
			return nil, 0, errors.WithStack(err)
		}
	}

	reader, err := connector.Read(ctx, workspace.ObjectKey(sha))
	if err != nil {
		return nil, 0, errors.WithStack(err)
	}

	return reader, size, nil
}

// OpenRecordedBlob opens a content by a digest the conversation recorded,
// such as the picture a tool result showed, whether or not the published
// revision still holds it: objects are kept once written. The principal
// must still open the workspace. Only digests the server stored itself are
// passed here, never one a request names. The content is read up to max
// bytes, port.ErrInvalid beyond.
func (w *Workspaces) OpenRecordedBlob(ctx context.Context, principal *Principal, workspaceID, sha string, max int64) ([]byte, error) {
	workspace, err := w.Get(ctx, principal, workspaceID)
	if err != nil {
		return nil, err
	}

	connector, _, err := w.connector(ctx, workspace.StorageID, workspace.OwnerID)
	if err != nil {
		return nil, err
	}

	reader, err := connector.Read(ctx, workspace.ObjectKey(sha))
	if err != nil {
		return nil, errors.WithStack(err)
	}
	defer func() { _ = reader.Close() }()

	data, err := io.ReadAll(io.LimitReader(reader, max+1))
	if err != nil {
		return nil, errors.WithStack(err)
	}

	if int64(len(data)) > max {
		return nil, errors.Wrap(port.ErrInvalid, "the content is too large")
	}

	return data, nil
}

// Committed is the outcome of a published batch.
type Committed struct {
	Revision *model.Revision
	// Replayed is true when the batch had already been applied: nothing
	// was published this time.
	Replayed bool
}

// Commit publishes a batch as the next revision of a workspace, or refuses
// it whole with a *CommitError.
func (w *Workspaces) Commit(ctx context.Context, principal *Principal, workspaceID string, batch model.Batch) (*Committed, error) {
	workspace, err := w.Get(ctx, principal, workspaceID)
	if err != nil {
		return nil, err
	}

	// The origin decides whether a read is required, so only the origins a
	// client may speak for are accepted. An unknown one would otherwise be
	// read as "no read needed".
	//
	// The origin itself is the browser's word: the sandbox that knows who
	// wrote a file runs there. This check is the second line, after the
	// guard of the sandbox, and it is what holds a server tool's output,
	// whose origin the server sets itself.
	for _, upsert := range batch.Upserts {
		if !clientOrigin(upsert.Origin) {
			return nil, errors.WithStack(&CommitError{Code: CommitInvalid, Path: upsert.Path})
		}
	}

	for _, removal := range batch.Removed {
		if !clientOrigin(removal.Origin) {
			return nil, errors.WithStack(&CommitError{Code: CommitInvalid, Path: removal.Path})
		}
	}

	return w.commit(ctx, workspace, batch, principal.Policies.Limits(), false)
}

func clientOrigin(origin model.Origin) bool {
	return origin == model.OriginHuman || origin == model.OriginAgent || origin == model.OriginPlugin || origin == model.OriginSync
}

func (w *Workspaces) commit(ctx context.Context, workspace *model.Workspace, batch model.Batch, limits model.Limits, activate bool) (*Committed, error) {
	if batch.OperationID == "" || len(batch.OperationID) > 128 {
		return nil, errors.WithStack(&CommitError{Code: CommitInvalid})
	}

	// A batch that was already applied is answered with what it produced.
	// This comes before every other check: the lease or the revision may
	// have moved on since, and the caller only wants to know it went in.
	previous, err := w.Store.FindRevisionByOperation(ctx, workspace.ID, batch.OperationID)
	if err == nil {
		return &Committed{Revision: previous, Replayed: true}, nil
	}
	if !errors.Is(err, port.ErrNotFound) {
		return nil, errors.WithStack(err)
	}

	if batch.LeaseEpoch != workspace.LeaseEpoch {
		return nil, errors.WithStack(&CommitError{Code: CommitLeaseLost})
	}

	if batch.BaseRevision != workspace.Revision {
		return nil, errors.WithStack(&CommitError{Code: CommitRevisionConflict})
	}

	// The folder of lightness inside the folder of the workspace is not a
	// path of the workspace, and a path must fit in a key of the location
	// once in the folder.
	for _, upsert := range batch.Upserts {
		if workspace.Reserved(upsert.Path) || len(workspace.FileKey(upsert.Path)) > maxKeyBytes {
			return nil, errors.WithStack(&CommitError{Code: CommitInvalidPath, Path: upsert.Path})
		}
	}

	base, err := w.Manifest(ctx, workspace)
	if err != nil {
		return nil, err
	}

	next, fresh, err := applyBatch(base, batch, limits)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	connector, location, err := w.connector(ctx, workspace.StorageID, workspace.OwnerID)
	if err != nil {
		return nil, err
	}

	var total int64
	files := 0

	for _, entry := range next {
		if !entry.Dir {
			files++
			total += entry.Size
		}
	}

	switch {
	case limits.MaxFiles > 0 && files > limits.MaxFiles:
		return nil, errors.WithStack(&CommitError{Code: CommitQuota, Limit: "max_files"})
	case limits.MaxWorkspaceBytes > 0 && total > limits.MaxWorkspaceBytes:
		return nil, errors.WithStack(&CommitError{Code: CommitQuota, Limit: "max_workspace_bytes"})
	case location.QuotaBytes > 0 && total > location.QuotaBytes:
		return nil, errors.WithStack(&CommitError{Code: CommitQuota, Limit: "storage_quota"})
	}

	// Make the new contents final. They stay invisible: only a manifest
	// gives a content a path, and the manifest is not published yet.
	for sha, upsert := range fresh {
		err := connector.Commit(ctx, workspace.StagingKey(sha), workspace.ObjectKey(sha))
		if errors.Is(err, port.ErrNotFound) {
			return nil, errors.WithStack(&CommitError{Code: CommitMissingBlob, Path: upsert.Path})
		}
		if err != nil {
			return nil, errors.WithStack(err)
		}

		size, err := connector.Stat(ctx, workspace.ObjectKey(sha))
		if err != nil {
			return nil, errors.WithStack(err)
		}
		if size != upsert.Size {
			return nil, errors.WithStack(&CommitError{Code: CommitMissingBlob, Path: upsert.Path})
		}
	}

	revision := &model.Revision{
		WorkspaceID: workspace.ID,
		Number:      workspace.Revision + 1,
		OperationID: batch.OperationID,
		Manifest:    next,
		Bytes:       total,
		CreatedAt:   w.now(),
	}

	err = w.Store.PublishRevision(ctx, revision, batch.BaseRevision, batch.LeaseEpoch, activate)
	if errors.Is(err, port.ErrConflict) {
		// Somebody moved between the check and the publication. Tell
		// which of the two conditions broke.
		current, getErr := w.Store.GetWorkspace(ctx, workspace.ID)
		if getErr == nil && current.LeaseEpoch != batch.LeaseEpoch {
			return nil, errors.WithStack(&CommitError{Code: CommitLeaseLost})
		}

		return nil, errors.WithStack(&CommitError{Code: CommitRevisionConflict})
	}
	if err != nil {
		return nil, errors.WithStack(err)
	}

	// A copy of the manifest goes next to the objects, so the connector
	// alone can tell what a revision was. It is written once the revision
	// is published: before, a batch that loses the race would leave the
	// copy of a revision that never existed. The database is the
	// authority, so a copy that cannot be written does not undo the
	// publication; lightness verify and a restore write it again. It is
	// written after the answer: on a remote location it takes two round
	// trips, which every call of the agent that writes would wait for. The
	// first one, of a workspace being created, comes before the answer: the
	// workspace then has its objects as soon as it exists.
	if activate {
		w.copyManifest(connector, workspace, revision)
	} else {
		w.scheduleManifestCopy(connector, workspace, revision)
	}

	if workspace.LeaseHolder != "" {
		_ = w.Store.TouchLease(ctx, workspace.ID, workspace.LeaseHolder, w.now())
	}

	if workspace.FolderName() != "" {
		w.schedulePush(workspace.ID)
	}

	return &Committed{Revision: revision}, nil
}

// scheduleManifestCopy writes the manifest copy of a revision in the
// background. WaitFolders and StopFolders wait for it too, and it shares the
// bound of the writes to the folders. Each revision has its copy: they are
// not merged.
func (w *Workspaces) scheduleManifestCopy(connector port.Connector, workspace *model.Workspace, revision *model.Revision) {
	r := &w.folders

	// The decision is taken under the lock StopFolders sets closed with: a
	// copy it waits for counts before it waits.
	r.mu.Lock()
	if r.running == nil {
		r.running, r.again = map[string]bool{}, map[string]bool{}
		r.slots = make(chan struct{}, maxConcurrentPushes)
	}
	closed := r.closed
	if !closed {
		r.wg.Add(1)
	}
	r.mu.Unlock()

	// The server is stopping: the copy is written before the answer, which
	// the server waits for, as nothing would start it later.
	if closed {
		w.copyManifest(connector, workspace, revision)
		return
	}

	go func() {
		defer r.wg.Done()

		r.slots <- struct{}{}
		defer func() { <-r.slots }()

		w.copyManifest(connector, workspace, revision)
	}()
}

// copyManifest writes the manifest copy of a revision unless the workspace
// is deleted, under the lock the cleanup of a deleted workspace takes: the
// cleanup waits for a copy under way, which would otherwise land in the
// folder it empties, and a copy that comes after it sees the workspace
// deleted and writes nothing.
func (w *Workspaces) copyManifest(connector port.Connector, workspace *model.Workspace, revision *model.Revision) {
	lock := w.folders.lock(workspace.ID)
	lock.Lock()
	defer lock.Unlock()

	if w.workspaceGone(workspace.ID) {
		return
	}

	w.writeManifestCopy(connector, workspace, revision)
}

// workspaceGone tells whether a workspace is deleted. One that could not be
// read is not: its copy is written, and kept.
func (w *Workspaces) workspaceGone(workspaceID string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), manifestCopyTimeout)
	defer cancel()

	current, err := w.Store.GetWorkspace(ctx, workspaceID)
	if err != nil {
		slog.WarnContext(ctx, "could not read a workspace to write the manifest copy of a revision",
			slog.String("workspace", workspaceID), slog.String("error", err.Error()))

		return false
	}

	return current.Status == model.WorkspaceDeleted || current.Status == model.WorkspaceCleanupFailed
}

// manifestCopyTimeout bounds each step of the write of one manifest copy.
const manifestCopyTimeout = 2 * time.Minute

func (w *Workspaces) writeManifestCopy(connector port.Connector, workspace *model.Workspace, revision *model.Revision) {
	encoded, err := json.Marshal(revision.Manifest)
	if err != nil {
		return
	}

	key := workspace.RevisionKey(revision.Number)

	ctx, cancel := context.WithTimeout(context.Background(), manifestCopyTimeout)
	defer cancel()

	err = connector.WriteProvisional(ctx, key+".tmp", bytes.NewReader(encoded))
	if err == nil {
		err = connector.Commit(ctx, key+".tmp", key)
	}

	if err != nil {
		// A fresh context: the one of the write may be what ran out.
		cleanup, cancelCleanup := context.WithTimeout(context.Background(), manifestCopyTimeout)
		defer cancelCleanup()

		_ = connector.Delete(cleanup, key+".tmp")

		slog.Warn("could not write the manifest copy of a revision",
			slog.String("workspace", revision.WorkspaceID), slog.Int("revision", revision.Number), slog.String("error", err.Error()))
	}
}

// applyBatch computes the manifest a batch produces from a base, checking
// paths, the read-before-write rule and the file size limit. It returns the
// contents the base did not have, by digest.
func applyBatch(base model.Manifest, batch model.Batch, limits model.Limits) (model.Manifest, map[string]model.Upsert, error) {
	next := make(model.Manifest, len(base)+len(batch.Upserts))
	known := map[string]bool{}
	// sizes holds the one size a digest may have: the published one, or
	// the first a batch announces. The stored object is checked against
	// it, so every entry of the manifest is.
	sizes := map[string]int64{}

	for p, entry := range base {
		next[p] = entry
		if !entry.Dir {
			known[entry.SHA256] = true
			sizes[entry.SHA256] = entry.Size
		}
	}

	for _, removal := range batch.Removed {
		target, err := NormalizePath(removal.Path)
		if err != nil {
			return nil, nil, err
		}

		for p := range next {
			if p != target && !strings.HasPrefix(p, target+"/") {
				continue
			}

			// Checked against the base: what the origin must have read
			// is the published version, not one this batch wrote.
			if published, existed := base[p]; existed && !published.Dir && removal.Origin.NeedsRead() &&
				removal.ReadVersions[p] != published.SHA256 {
				return nil, nil, &CommitError{Code: CommitStaleRead, Path: p}
			}

			delete(next, p)
		}
	}

	fresh := map[string]model.Upsert{}

	for _, upsert := range batch.Upserts {
		target, err := NormalizePath(upsert.Path)
		if err != nil {
			return nil, nil, err
		}
		upsert.Path = target

		// A file cannot live under a file.
		for parent := path.Dir(target); parent != "."; parent = path.Dir(parent) {
			if entry, ok := next[parent]; ok && !entry.Dir {
				return nil, nil, &CommitError{Code: CommitInvalidPath, Path: target}
			}
		}

		published, existed := base[target]

		if existed && !published.Dir && upsert.Origin.NeedsRead() && upsert.ReadVersion != published.SHA256 {
			return nil, nil, &CommitError{Code: CommitStaleRead, Path: target}
		}

		if upsert.Dir {
			if current, ok := next[target]; ok && !current.Dir {
				return nil, nil, &CommitError{Code: CommitInvalidPath, Path: target}
			}

			next[target] = model.FileEntry{Dir: true, Mode: upsert.Mode}

			continue
		}

		// A directory with content cannot become a file.
		for p := range next {
			if strings.HasPrefix(p, target+"/") {
				return nil, nil, &CommitError{Code: CommitInvalidPath, Path: target}
			}
		}

		switch {
		case !validSHA(upsert.SHA256) || upsert.Size < 0:
			return nil, nil, &CommitError{Code: CommitInvalid, Path: target}
		case limits.MaxFileBytes > 0 && upsert.Size > limits.MaxFileBytes:
			return nil, nil, &CommitError{Code: CommitQuota, Path: target, Limit: "max_file_bytes"}
		}

		if size, seen := sizes[upsert.SHA256]; seen && size != upsert.Size {
			return nil, nil, &CommitError{Code: CommitInvalid, Path: target}
		}
		sizes[upsert.SHA256] = upsert.Size

		next[target] = model.FileEntry{SHA256: upsert.SHA256, Size: upsert.Size, Mode: upsert.Mode}

		if !known[upsert.SHA256] {
			fresh[upsert.SHA256] = upsert
		}
	}

	return next, fresh, nil
}

// Lease is the answer to a lease request.
type Lease struct {
	// Writer tells whether the requester holds the write lease.
	Writer   bool  `json:"writer"`
	Epoch    int64 `json:"epoch"`
	Revision int   `json:"revision"`
}

// AcquireLease asks for the write lease of a workspace for a tab. Without
// takeover, a lease another live tab holds is left alone and the requester
// reads only.
func (w *Workspaces) AcquireLease(ctx context.Context, principal *Principal, workspaceID, holder string, takeover bool) (*Lease, error) {
	if holder == "" || len(holder) > 128 {
		return nil, errors.WithStack(port.ErrInvalid)
	}

	if _, err := w.Get(ctx, principal, workspaceID); err != nil {
		return nil, err
	}

	now := w.now()

	workspace, err := w.Store.AcquireLease(ctx, workspaceID, holder, takeover, now, now.Add(-w.leaseTTL()))
	if err != nil {
		return nil, errors.WithStack(err)
	}

	return &Lease{Writer: workspace.LeaseHolder == holder, Epoch: workspace.LeaseEpoch, Revision: workspace.Revision}, nil
}

// CreateRequest describes a workspace to create.
type CreateRequest struct {
	Name      string
	StorageID string
	// Folder is the sub-folder of the location, as typed, that receives
	// the folder of the workspace. Empty for the root of the location.
	Folder string
	// TemplateKey is empty for an empty workspace.
	TemplateKey string
	ModelID     string
}

// Created is a new workspace, with what was left out of it.
type Created struct {
	Workspace *model.Workspace
	// Omitted lists the optional dependencies of the template that were
	// unavailable.
	Omitted []model.TemplateDependency
}

// CheckTemplate resolves the dependencies of a template for a principal. A
// required dependency that is missing or not allowed is a *DependencyError;
// optional ones are returned as omitted.
func (w *Workspaces) CheckTemplate(ctx context.Context, principal *Principal, template *model.WorkspaceTemplate) ([]model.TemplateDependency, error) {
	var omitted []model.TemplateDependency

	for _, dependency := range template.Spec.Dependencies {
		// A template published before 0.20 may depend on a knowledge base,
		// a family that is gone: the dependency no longer means anything.
		if dependency.Kind == model.RetiredKnowledge {
			continue
		}

		available := principal.Policies.Evaluate(dependency.Kind, dependency.ID, nil).Allowed

		if available {
			checker, ok := w.Dependencies[dependency.Kind]
			if !ok {
				available = false
			} else {
				exists, err := checker(ctx, principal, dependency.ID)
				if err != nil {
					return nil, errors.WithStack(err)
				}
				available = exists
			}
		}

		switch {
		case available:
		case dependency.Required:
			return nil, errors.WithStack(&DependencyError{Kind: dependency.Kind, ID: dependency.ID})
		default:
			omitted = append(omitted, dependency)
		}
	}

	return omitted, nil
}

// Create makes a workspace visible complete, or not at all. The workspace
// row exists in the creating state while its first revision is published;
// the same transaction that publishes the revision makes it active.
func (w *Workspaces) Create(ctx context.Context, principal *Principal, req CreateRequest) (*Created, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" || utf8.RuneCountInString(name) > 120 {
		return nil, errors.Wrap(port.ErrInvalid, "workspace name")
	}

	if err := w.RequireStorage(ctx, principal, req.StorageID); err != nil {
		return nil, err
	}

	if _, _, err := w.connector(ctx, req.StorageID, principal.User.ID); err != nil {
		return nil, err
	}

	subFolder, err := model.SubFolder(req.Folder)
	if err != nil {
		return nil, errors.WithStack(&FolderError{})
	}

	now := w.now()

	workspace := &model.Workspace{
		ID:        uuid.NewString(),
		OwnerID:   principal.User.ID,
		Name:      name,
		StorageID: req.StorageID,
		Status:    model.WorkspaceCreating,
		ModelID:   req.ModelID,
		CreatedAt: now,
		UpdatedAt: now,
	}

	created := &Created{Workspace: workspace}

	var files []model.TemplateFile

	if req.TemplateKey != "" {
		if err := principal.Require(model.ResourceTemplate, req.TemplateKey); err != nil {
			return nil, errors.WithStack(err)
		}

		// A template that is turned off does not exist for a creation.
		disabled, err := w.Store.DefinitionsDisabled(ctx, model.DefinitionTemplate)
		if err != nil {
			return nil, errors.WithStack(err)
		}

		if disabled[req.TemplateKey] {
			return nil, errors.Wrapf(port.ErrNotFound, "template %q is turned off", req.TemplateKey)
		}

		template, err := w.Store.PublishedTemplate(ctx, req.TemplateKey)
		if err != nil {
			return nil, errors.WithStack(err)
		}

		omitted, err := w.CheckTemplate(ctx, principal, template)
		if err != nil {
			return nil, err
		}

		created.Omitted = omitted
		files = template.Spec.Files
		workspace.TemplateKey = template.Key
		workspace.TemplateVersion = template.Version
		workspace.Restriction = template.Spec.Restrictions

		if workspace.ModelID == "" {
			workspace.ModelID = template.Spec.DefaultModel
		}
	}

	// The model is a preference, checked again before every send. Here it
	// only has to be one the user could pick.
	if workspace.ModelID != "" && !principal.Policies.Evaluate(model.ResourceModel, workspace.ModelID, Restriction(workspace)).Allowed {
		if req.ModelID != "" {
			return nil, errors.WithStack(&ModelNotAllowedError{
				ModelID:  req.ModelID,
				Decision: principal.Policies.Evaluate(model.ResourceModel, req.ModelID, Restriction(workspace)),
			})
		}

		workspace.ModelID = ""
	}

	if err := w.insertWithFolder(ctx, workspace, subFolder, name); err != nil {
		return nil, err
	}

	if err := w.publishInitial(ctx, principal, workspace, files); err != nil {
		// Nothing was made visible. Remove what was written.
		w.discard(context.WithoutCancel(ctx), workspace)

		return nil, err
	}

	workspace.Status = model.WorkspaceActive
	workspace.Revision = 1

	w.Onboarding.Did(ctx, principal.User.ID, model.OnboardingWorkspace)
	if workspace.ModelID != "" {
		w.Onboarding.Did(ctx, principal.User.ID, model.OnboardingModel)
	}

	return created, nil
}

// insertWithFolder gives a new workspace its folder and inserts it. The
// choice and the insertion go together, alone on the instance: two
// workspaces never nest by a race. The upload of its files is left out.
func (w *Workspaces) insertWithFolder(ctx context.Context, workspace *model.Workspace, subFolder, name string) error {
	creating := w.folders.creating(workspace.StorageID)
	creating.Lock()
	defer creating.Unlock()

	// The short identifier makes a collision rare; one more draw settles
	// the one that happens.
	for attempt := 0; ; attempt++ {
		folder := model.WorkspaceFolder(subFolder, name)
		workspace.Folder = &folder

		// The folder of another workspace holds its files, and its own
		// folder of lightness: a workspace never goes inside one.
		overlaps, err := w.Store.FolderOverlaps(ctx, workspace.StorageID, folder, model.FolderAncestors(folder))
		if err != nil {
			return errors.WithStack(err)
		}
		if overlaps {
			return errors.WithStack(&FolderError{Inside: true})
		}

		err = w.Store.CreateWorkspace(ctx, workspace)
		if err == nil {
			return nil
		}

		if !errors.Is(err, port.ErrConflict) || attempt == 4 {
			return errors.WithStack(err)
		}
	}
}

func (w *Workspaces) publishInitial(ctx context.Context, principal *Principal, workspace *model.Workspace, files []model.TemplateFile) error {
	limits := principal.Policies.Limits()
	batch := model.Batch{OperationID: "create:" + workspace.ID}

	for _, file := range files {
		sum := sha256.Sum256([]byte(file.Content))
		sha := hex.EncodeToString(sum[:])

		if err := w.putBlob(ctx, workspace, sha, strings.NewReader(file.Content), limits.MaxFileBytes); err != nil {
			return err
		}

		batch.Upserts = append(batch.Upserts, model.Upsert{
			Path: file.Path, SHA256: sha, Size: int64(len(file.Content)), Mode: 0o644, Origin: model.OriginSystem,
		})
	}

	_, err := w.commit(ctx, workspace, batch, limits, true)

	return err
}

// discard hides a workspace and removes its objects.
func (w *Workspaces) discard(ctx context.Context, workspace *model.Workspace) {
	now := w.now()

	workspace.Status = model.WorkspaceDeleted
	workspace.DeletedAt = &now
	workspace.UpdatedAt = now

	if err := w.Store.UpdateWorkspace(ctx, workspace); err != nil {
		return
	}

	// A failed cleanup is flagged on the workspace for the administrator.
	_ = w.cleanup(ctx, workspace)
}

// cleanup removes the objects of a deleted workspace. On failure the
// workspace is flagged for the administrator; it stays invisible to its
// owner either way.
func (w *Workspaces) cleanup(ctx context.Context, workspace *model.Workspace) error {
	// A write to the folder under way finishes first: it would otherwise
	// put files back once the folder is gone.
	lock := w.folders.lock(workspace.ID)
	lock.Lock()
	defer lock.Unlock()

	connector, _, err := w.connector(ctx, workspace.StorageID, workspace.OwnerID)
	if err == nil {
		err = connector.DeletePrefix(ctx, workspace.StoragePrefix())
	}

	if err == nil {
		err = w.Store.ClearSyncEntries(ctx, workspace.ID)
	}

	// The folder is gone: another workspace may take it now, not before.
	if err == nil && workspace.Folder != nil {
		err = w.Store.ReleaseFolder(ctx, workspace.ID)
	}

	status := model.WorkspaceDeleted
	if err != nil {
		status = model.WorkspaceCleanupFailed
	}

	if workspace.Status != status {
		workspace.Status = status
		workspace.UpdatedAt = w.now()

		if updateErr := w.Store.UpdateWorkspace(ctx, workspace); updateErr != nil {
			return errors.WithStack(updateErr)
		}
	}

	return errors.WithStack(err)
}

// Rename changes the name of a workspace.
func (w *Workspaces) Rename(ctx context.Context, principal *Principal, workspaceID, name string) (*model.Workspace, error) {
	workspace, err := w.Get(ctx, principal, workspaceID)
	if err != nil {
		return nil, err
	}

	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 120 {
		return nil, errors.Wrap(port.ErrInvalid, "workspace name")
	}

	workspace.Name = name
	workspace.UpdatedAt = w.now()

	return workspace, errors.WithStack(w.Store.UpdateWorkspace(ctx, workspace))
}

// SelectModel records the model the user picked. It must be one of their
// effective catalog, and may read the objects the conversation uses; it is
// checked again before every send.
func (w *Workspaces) SelectModel(ctx context.Context, principal *Principal, objects *PluginObjects, workspaceID, modelID string) (*model.Workspace, error) {
	workspace, err := w.Get(ctx, principal, workspaceID)
	if err != nil {
		return nil, err
	}

	if err := objects.CheckModel(ctx, principal, workspace, modelID); err != nil {
		return nil, err
	}

	workspace.ModelID = modelID
	workspace.UpdatedAt = w.now()

	if err := w.Store.UpdateWorkspace(ctx, workspace); err != nil {
		return nil, errors.WithStack(err)
	}

	if modelID != "" {
		w.Onboarding.Did(ctx, principal.User.ID, model.OnboardingModel)
	}

	return workspace, nil
}

// CleanupPendingError means a workspace was deleted for its owner but its
// objects could not be removed.
type CleanupPendingError struct{}

func (e *CleanupPendingError) Error() string { return "workspace deleted, cleanup pending" }

// Delete removes a workspace. The caller repeats its name as confirmation.
// The workspace disappears first; its objects are removed after. When that
// fails, a *CleanupPendingError says so, and the data does not come back.
func (w *Workspaces) Delete(ctx context.Context, principal *Principal, workspaceID, confirmName string) error {
	workspace, err := w.Store.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return errors.WithStack(err)
	}

	// Deleting does not need the storage to be allowed or reachable: a
	// user must be able to get rid of a workspace on a withdrawn location.
	if workspace.OwnerID != principal.User.ID || workspace.Status != model.WorkspaceActive {
		return errors.WithStack(port.ErrNotFound)
	}

	if confirmName != workspace.Name {
		return errors.Wrap(port.ErrInvalid, "the confirmation does not match the workspace name")
	}

	now := w.now()
	workspace.Status = model.WorkspaceDeleted
	workspace.DeletedAt = &now
	workspace.UpdatedAt = now

	if err := w.Store.UpdateWorkspace(ctx, workspace); err != nil {
		return errors.WithStack(err)
	}

	// The request may be cancelled once the workspace is hidden; the
	// cleanup should still run.
	ctx = context.WithoutCancel(ctx)

	if w.OnDelete != nil {
		if err := w.OnDelete(ctx, workspace.ID); err != nil {
			return errors.WithStack(err)
		}
	}

	if err := w.cleanup(ctx, workspace); err != nil {
		return errors.WithStack(&CleanupPendingError{})
	}

	return nil
}

// RetryCleanup removes the objects a failed deletion left. It is an
// administration operation.
func (w *Workspaces) RetryCleanup(ctx context.Context, workspaceID string) error {
	workspace, err := w.Store.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return errors.WithStack(err)
	}

	if workspace.Status != model.WorkspaceCleanupFailed {
		return errors.WithStack(port.ErrNotFound)
	}

	return w.cleanup(ctx, workspace)
}

// SortedPaths returns the paths of a manifest in order.
func SortedPaths(manifest model.Manifest) []string {
	paths := make([]string, 0, len(manifest))
	for p := range manifest {
		paths = append(paths, p)
	}

	sort.Strings(paths)

	return paths
}

// Diagnose exercises a connector in a namespace of its own: write, publish,
// read back, delete. It names the step that failed.
func Diagnose(ctx context.Context, connector port.Connector) error {
	prefix := "diagnostic/" + uuid.NewString() + "/"
	staging, final := prefix+"staging", prefix+"object"
	payload := []byte("lightness diagnostic " + uuid.NewString())

	defer func() { _ = connector.DeletePrefix(context.WithoutCancel(ctx), prefix) }()

	if err := connector.WriteProvisional(ctx, staging, bytes.NewReader(payload)); err != nil {
		return errors.Wrap(err, "write")
	}

	if err := connector.Commit(ctx, staging, final); err != nil {
		return errors.Wrap(err, "publish")
	}

	reader, err := connector.Read(ctx, final)
	if err != nil {
		return errors.Wrap(err, "read")
	}

	got, err := io.ReadAll(io.LimitReader(reader, int64(len(payload))+1))
	reader.Close()

	if err != nil {
		return errors.Wrap(err, "read")
	}
	if !bytes.Equal(got, payload) {
		return errors.New("read: the content read back differs from the content written")
	}

	if err := connector.Delete(ctx, final); err != nil {
		return errors.Wrap(err, "delete")
	}

	if _, err := connector.Stat(ctx, final); !errors.Is(err, port.ErrNotFound) {
		return errors.New("delete: the object is still there")
	}

	return nil
}

// ReadPublished returns the content of a file of the published revision, or
// ErrNotFound. Files larger than max are cut: the callers read instructions
// and skills, which have no reason to be large.
func (w *Workspaces) ReadPublished(ctx context.Context, workspace *model.Workspace, manifest model.Manifest, p string, max int64) (string, error) {
	entry, ok := manifest[p]
	if !ok || entry.Dir {
		return "", errors.WithStack(port.ErrNotFound)
	}

	connector, _, err := w.connector(ctx, workspace.StorageID, workspace.OwnerID)
	if err != nil {
		return "", err
	}

	reader, err := connector.Read(ctx, workspace.ObjectKey(entry.SHA256))
	if err != nil {
		return "", errors.WithStack(err)
	}
	defer reader.Close()

	data, err := io.ReadAll(io.LimitReader(reader, max+1))
	if err != nil {
		return "", errors.WithStack(err)
	}

	if int64(len(data)) > max {
		// Say so: instructions that stop in the middle of a sentence
		// would otherwise be read as complete.
		return strings.ToValidUTF8(string(data[:max]), "") + "\n[cut here: the file is larger than what is loaded]", nil
	}

	return strings.ToValidUTF8(string(data), "�"), nil
}
