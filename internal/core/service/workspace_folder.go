package service

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/google/uuid"
	"github.com/pkg/errors"
	"golang.org/x/text/unicode/norm"
)

// The files of a workspace with a folder, on a location with readable
// files, live under their real names in that folder. lightness stays the
// authority: what changes there comes back as a revision. The state both
// sides last agreed on, per path, is a WorkspaceSyncEntry.
//
// This file writes the published revision to the folder. It never writes
// over, nor removes, a file changed in the folder since it last saw it: the
// next synchronisation brings that change back first.

// folderRunner runs the writes to the folders, one at a time per
// workspace, a publication during a write asking for one more.
type folderRunner struct {
	mu      sync.Mutex
	running map[string]bool
	again   map[string]bool
	locks   map[string]*sync.Mutex
	closed  bool
	wg      sync.WaitGroup
	// slots bounds the writes under way at once, all workspaces together:
	// a start resumes every folder.
	slots chan struct{}
}

// creating serialises, on one location, the choice of a new folder with its
// insertion: two workspaces never nest by a race. The folder of a deleted
// workspace counts until its cleanup released it. The other locations go
// on.
func (r *folderRunner) creating(storageID string) *sync.Mutex {
	return r.lock("storage:" + storageID)
}

func (r *folderRunner) lock(workspaceID string) *sync.Mutex {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.locks == nil {
		r.locks = map[string]*sync.Mutex{}
	}

	lock, ok := r.locks[workspaceID]
	if !ok {
		lock = &sync.Mutex{}
		r.locks[workspaceID] = lock
	}

	return lock
}


// schedulePush writes the folder of a workspace in the background, after a
// publication.
func (w *Workspaces) schedulePush(workspaceID string) {
	r := &w.folders

	r.mu.Lock()
	if r.running == nil {
		r.running, r.again = map[string]bool{}, map[string]bool{}
		r.slots = make(chan struct{}, maxConcurrentPushes)
	}

	if r.running[workspaceID] {
		r.again[workspaceID] = true
		r.mu.Unlock()

		return
	}

	if r.closed {
		// The server is stopping: the next start resumes the folder.
		r.mu.Unlock()

		return
	}

	r.running[workspaceID] = true
	r.wg.Add(1)
	r.mu.Unlock()

	go func() {
		defer r.wg.Done()

		r.slots <- struct{}{}
		defer func() { <-r.slots }()

		for {
			// A location that does not answer does not hold the workspace
			// for ever: the next publication, or the next start, tries
			// again.
			ctx, cancel := context.WithTimeout(context.Background(), pushTimeout)
			err := w.PushFolder(ctx, workspaceID)
			cancel()

			if err != nil {
				slog.Warn("could not write the folder of a workspace", slog.String("workspace", workspaceID), slog.String("error", err.Error()))
			}

			r.mu.Lock()
			if !r.again[workspaceID] {
				delete(r.running, workspaceID)
				r.mu.Unlock()

				return
			}

			delete(r.again, workspaceID)
			r.mu.Unlock()
		}
	}()
}

// maxConcurrentPushes bounds the folders written at once.
const maxConcurrentPushes = 4

// pushTimeout bounds one write to the folder of a workspace.
const pushTimeout = 10 * time.Minute

// WaitFolders waits for the writes to the folders under way.
func (w *Workspaces) WaitFolders() {
	w.folders.wg.Wait()
}

// StopFolders waits for the writes to the folders under way, and starts no
// other: the server is stopping, and the next start resumes the folders.
func (w *Workspaces) StopFolders() {
	w.folders.mu.Lock()
	w.folders.closed = true
	w.folders.mu.Unlock()

	w.folders.wg.Wait()
}

// ResumeFolders writes the folder of every active workspace that has one,
// at startup: a write that a restart or an unreachable location cut short
// catches up.
func (w *Workspaces) ResumeFolders(ctx context.Context) error {
	w.folders.mu.Lock()
	w.folders.closed = false
	w.folders.mu.Unlock()

	workspaces, err := w.Store.ListWorkspacesByStatus(ctx, model.WorkspaceActive)
	if err != nil {
		return errors.WithStack(err)
	}

	for _, workspace := range workspaces {
		if workspace.FolderName() != "" {
			w.schedulePush(workspace.ID)
		}
	}

	return nil
}

// folderFiles scans the folder of a workspace: the files under their real
// names, by workspace path, without the folder of lightness. A name the
// workspace could not hold is left out, and listed apart.
func folderFiles(ctx context.Context, connector port.Connector, workspace *model.Workspace, manifest model.Manifest) (map[string]port.ObjectInfo, []string, error) {
	objects, err := connector.Scan(ctx, workspace.StoragePrefix())
	if err != nil {
		return nil, nil, errors.WithStack(err)
	}

	files, refused := filesOf(objects, workspace, manifest)

	return files, refused, nil
}

// filesOf sorts what a scan of the folder of a workspace found, for
// folderFiles.
func filesOf(objects []port.ObjectInfo, workspace *model.Workspace, manifest model.Manifest) (map[string]port.ObjectInfo, []string) {
	files := make(map[string]port.ObjectInfo, len(objects))
	// canonical names, by their composed form, the path that took it.
	canonical := map[string]string{}

	raw := func(o port.ObjectInfo) string { return strings.TrimPrefix(o.Key, workspace.StoragePrefix()) }

	// rank orders twins: the name the workspace holds, then the one
	// written composed.
	rank := func(o port.ObjectInfo) int {
		// The very name the workspace holds, not only its composed form.
		if _, held := manifest[raw(o)]; held {
			return 2
		}
		if raw(o) == norm.NFC.String(raw(o)) {
			return 1
		}

		return 0
	}

	var refused []string

	for _, object := range objects {
		// A connector answers for the prefix only; anything else is not a
		// file of the folder.
		if !strings.HasPrefix(object.Key, workspace.StoragePrefix()) {
			continue
		}

		p := strings.TrimPrefix(object.Key, workspace.StoragePrefix())
		if workspace.Reserved(p) {
			continue
		}

		// A name written by a Mac comes decomposed: the workspace takes it
		// composed, unless it holds that very name already.
		if _, held := manifest[p]; !held {
			p = norm.NFC.String(p)
		}

		if _, err := NormalizePath(p); err != nil || len(workspace.FileKey(p)) > maxKeyBytes {
			refused = append(refused, p)

			continue
		}

		// Two names of the folder that differ only by their Unicode form
		// are one name: the one the workspace holds, or else the one
		// written composed, keeps it; the other is named, not lost from
		// view.
		c := norm.NFC.String(p)
		if q, taken := canonical[c]; taken {
			if rank(object) > rank(files[q]) {
				refused = append(refused, raw(files[q]))
				delete(files, q)
				files[p], canonical[c] = object, p
			} else {
				refused = append(refused, raw(object))
			}

			continue
		}

		// The key stays the one of the location, decomposed or not.
		files[p], canonical[c] = object, p
	}

	return files, refused
}

// syncTarget opens the connector of a workspace whose files are synchronised
// with its folder, or returns nil when they are not.
func (w *Workspaces) syncTarget(ctx context.Context, workspace *model.Workspace) (port.Connector, error) {
	if workspace.FolderName() == "" || workspace.Status != model.WorkspaceActive {
		return nil, nil
	}

	// The location first: one without readable files needs no connector,
	// nor the secrets it unseals.
	location, err := w.Store.GetStorage(ctx, workspace.StorageID)
	if err != nil && !errors.Is(err, port.ErrNotFound) {
		return nil, errors.WithStack(err)
	}
	if err == nil && !location.ReadableFiles {
		return nil, nil
	}

	connector, _, err := w.connector(ctx, workspace.StorageID, workspace.OwnerID)

	return connector, err
}

// PushFolder writes the published revision of a workspace to its folder.
func (w *Workspaces) PushFolder(ctx context.Context, workspaceID string) error {
	lock := w.folders.lock(workspaceID)
	lock.Lock()
	defer lock.Unlock()

	workspace, err := w.Store.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return errors.WithStack(err)
	}

	connector, err := w.syncTarget(ctx, workspace)
	if err != nil || connector == nil {
		return err
	}

	manifest, err := w.Manifest(ctx, workspace)
	if err != nil {
		return err
	}

	remote, refusedList, err := folderFiles(ctx, connector, workspace, manifest)
	if err != nil {
		return err
	}

	// A name of the folder the workspace cannot tell apart is there, not
	// missing: nothing is written over it, nor removed.
	refused := setOf(refusedList)

	list, err := w.Store.ListSyncEntries(ctx, workspace.ID)
	if err != nil {
		return errors.WithStack(err)
	}

	entries := make(map[string]model.WorkspaceSyncEntry, len(list))
	for _, entry := range list {
		entries[entry.Path] = entry
	}

	var (
		writes  []string
		agreed  []model.WorkspaceSyncEntry
		removed []string
		// The first file that failed: the others go on, and the next
		// write tries it again.
		failed error
	)

	for p, file := range manifest {
		if file.Dir || refused[p] {
			continue
		}

		entry, known := entries[p]
		object, present := remote[p]

		switch {
		case !known && !present:
			writes = append(writes, p)
		case !known:
			// Already in the folder, unknown to lightness: the next
			// synchronisation compares the two.
		case !present:
			// Removed from the folder. Changed in lightness since, it goes
			// back; unchanged, the next synchronisation removes it.
			if entry.SHA256 != file.SHA256 {
				writes = append(writes, p)
			}
		case object.Tag == entry.Tag:
			if entry.SHA256 != file.SHA256 {
				writes = append(writes, p)
			}
		case entry.SeenTag != "" && object.Tag == entry.SeenTag && w.landed(manifest, entry):
			// The change of the folder is in the workspace now.
			if file.SHA256 == entry.SeenSHA256 {
				agreed = append(agreed, model.WorkspaceSyncEntry{WorkspaceID: workspace.ID, Path: p, SHA256: file.SHA256, Tag: object.Tag, UpdatedAt: w.now()})
			} else {
				// It landed apart, in a conflict: the version of
				// lightness takes the path back.
				writes = append(writes, p)
			}
		default:
			// Changed in the folder since: left to the synchronisation.
		}
	}

	var deletes []string

	for p, entry := range entries {
		if file, ok := manifest[p]; (ok && !file.Dir) || refused[p] {
			continue
		}

		object, present := remote[p]

		switch {
		case !present:
			removed = append(removed, p)
		case object.Tag == entry.Tag, entry.SeenTag != "" && object.Tag == entry.SeenTag && w.landed(manifest, entry):
			deletes = append(deletes, p)
		}
	}

	// The contents go to the location first, out of the folder: that is
	// the long part.
	staged := make(map[string]string, len(writes))

	for _, p := range writes {
		staging, err := w.stageFile(ctx, connector, workspace, manifest[p].SHA256)
		if err != nil {
			failed = cmp.Or(failed, errors.Wrapf(err, "write %q", p))

			continue
		}

		staged[p] = staging
	}

	// Then the folder is read again: a path changed there since the first
	// scan is left to the synchronisation, neither written over nor
	// removed.
	var fresh map[string]port.ObjectInfo
	if len(staged) > 0 || len(deletes) > 0 {
		if fresh, _, err = folderFiles(ctx, connector, workspace, manifest); err != nil {
			for _, staging := range staged {
				dropStaging(ctx, connector, staging)
			}

			return errors.WithStack(err)
		}
	}

	unchanged := func(p string) bool {
		before, was := remote[p]
		now, is := fresh[p]

		return was == is && (!was || before.Tag == now.Tag)
	}

	for _, p := range deletes {
		if !unchanged(p) {
			continue
		}

		if err := connector.Delete(ctx, remote[p].Key); err != nil {
			failed = cmp.Or(failed, errors.Wrapf(err, "remove %q", p))

			continue
		}

		// Gone from the folder: a file the workspace puts in its place,
		// or under it, may go.
		delete(fresh, p)
		removed = append(removed, p)
	}

	written := writes[:0]

	for _, p := range writes {
		staging, ok := staged[p]
		if !ok {
			continue
		}

		if !unchanged(p) {
			dropStaging(ctx, connector, staging)

			continue
		}

		// Files of the folder under p, or a file of the folder above it: a
		// bucket would take the file next to them, and the next
		// synchronisation would leave both out. Nothing is written.
		if holdsFiles(fresh, p) || hasFileAncestor(fresh, p) {
			dropStaging(ctx, connector, staging)
			failed = cmp.Or(failed, errors.Errorf("write %q: the folder holds a directory there", p))

			continue
		}

		// A file already there keeps its key, decomposed or not: another
		// name next to it would make two of one path.
		target := workspace.FileKey(p)
		if object, ok := remote[p]; ok {
			target = object.Key
		}

		// A directory of the folder where the workspace now has a file is
		// left alone: the write fails until someone removes it there.
		// Nothing of the folder is ever removed to make room.
		if err := connector.Commit(ctx, staging, target); err != nil {
			dropStaging(ctx, connector, staging)
			failed = cmp.Or(failed, errors.Wrapf(err, "write %q", p))

			continue
		}

		written = append(written, p)
	}

	writes = written

	if len(writes) > 0 {
		// The tags the location gave the files just written.
		after, _, err := folderFiles(ctx, connector, workspace, manifest)
		if err != nil {
			// The writes happened: an entry without a tag says so, and the
			// next synchronisation compares the contents.
			failed = cmp.Or(failed, err)
			after = nil
		}

		for _, p := range writes {
			file := manifest[p]
			entry := model.WorkspaceSyncEntry{WorkspaceID: workspace.ID, Path: p, SHA256: file.SHA256, UpdatedAt: w.now()}

			// The tag is kept only for the content just written, read back
			// after the scan: a change made there in between, of any size,
			// leaves an entry without a tag, and the next synchronisation
			// compares the contents.
			if object, ok := after[p]; ok && object.Size == file.Size && w.holds(ctx, connector, object.Key, file.SHA256) {
				entry.Tag = object.Tag
			}

			agreed = append(agreed, entry)
		}
	}

	if err := w.Store.SaveSyncEntries(ctx, agreed); err != nil {
		return errors.WithStack(err)
	}

	if err := w.Store.DeleteSyncEntries(ctx, workspace.ID, removed); err != nil {
		return errors.WithStack(err)
	}

	return failed
}

// landed tells whether the change of the folder an entry saw is in the
// published revision, at its path or at the copy of a conflict.
func (w *Workspaces) landed(manifest model.Manifest, entry model.WorkspaceSyncEntry) bool {
	landed := entry.Landed
	if landed == "" {
		landed = entry.Path
	}

	file, ok := manifest[landed]
	if ok && !file.Dir && file.SHA256 == entry.SeenSHA256 {
		return true
	}

	// A conflict resolved by taking the version of the folder at the path
	// itself: it landed too.
	file, ok = manifest[entry.Path]

	return ok && !file.Dir && file.SHA256 == entry.SeenSHA256
}

// cleanupTimeout bounds the removal of a provisional key after a failure,
// which the location that just failed may not answer.
const cleanupTimeout = 30 * time.Second

// dropStaging removes a provisional key, on a failure, whatever the context
// of the work became.
func dropStaging(ctx context.Context, connector port.Connector, staging string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()

	_ = connector.Delete(ctx, staging)
}

// stageFile copies a content of the workspace to a provisional key of its
// own, which a Commit gives its real name: the staging key of the digest
// belongs to the batches.
func (w *Workspaces) stageFile(ctx context.Context, connector port.Connector, workspace *model.Workspace, sha string) (string, error) {
	reader, err := connector.Read(ctx, workspace.ObjectKey(sha))
	if err != nil {
		return "", errors.WithStack(err)
	}
	defer reader.Close()

	staging := workspace.StagingKey("file-" + uuid.NewString())

	if err := connector.WriteProvisional(ctx, staging, reader); err != nil {
		dropStaging(ctx, connector, staging)

		return "", errors.WithStack(err)
	}

	return staging, nil
}

// SyncChange is a change of the folder for the browser to apply to the
// workspace, then publish with the origin sync.
type SyncChange struct {
	Path    string `json:"path"`
	SHA256  string `json:"sha256,omitempty"`
	Size    int64  `json:"size,omitempty"`
	Removed bool   `json:"removed,omitempty"`
	// ConflictOf is the path changed on both sides: the version of the
	// folder arrives at Path, the one of lightness stays there.
	ConflictOf string `json:"conflict_of,omitempty"`
}

// SyncSkipped is a file of the folder that the workspace cannot take.
type SyncSkipped struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// SyncResult is what a synchronisation found in the folder.
type SyncResult struct {
	// Enabled is false for a workspace whose files are not synchronised.
	Enabled bool          `json:"enabled"`
	Changes []SyncChange  `json:"changes"`
	Skipped []SyncSkipped `json:"skipped,omitempty"`
	// Removals is set when the folder lost too many files at once: nothing
	// is handed until the person confirms.
	Removals int `json:"removals,omitempty"`
	Files    int `json:"files,omitempty"`
}

// Suspended tells a synchronisation that waits for a confirmation.
func (r *SyncResult) Suspended() bool {
	return r.Removals > 0
}

// The guard on removals: at least this many files, and at least half of
// them, gone from the folder at once. A folder that is missing as a whole
// needs no such count.
const (
	massRemovalCount = 5
	massRemovalShare = 2
)

// SyncFolder reads the changes made in the folder of a workspace since both
// sides last agreed, stores their contents, and returns them for the
// browser to apply. Only the tab that holds the write lease, holder at
// leaseEpoch, asks: it is the one that publishes them. With
// confirmRemovals, a mass removal goes through.
func (w *Workspaces) SyncFolder(ctx context.Context, principal *Principal, workspaceID, holder string, leaseEpoch int64, confirmRemovals bool) (*SyncResult, error) {
	workspace, err := w.Get(ctx, principal, workspaceID)
	if err != nil {
		return nil, err
	}

	lock := w.folders.lock(workspace.ID)
	lock.Lock()
	defer lock.Unlock()

	// A deletion may have taken the lock first: the workspace is read
	// again under it.
	if workspace, err = w.Store.GetWorkspace(ctx, workspace.ID); err != nil {
		return nil, errors.WithStack(err)
	}

	// The lease must still be alive, as for a turn: a tab that stopped
	// renewing it no longer writes.
	alive := workspace.LeaseSeenAt.After(w.now().Add(-w.leaseTTL()))
	if holder == "" || holder != workspace.LeaseHolder || leaseEpoch != workspace.LeaseEpoch || !alive {
		return nil, errors.WithStack(&CommitError{Code: CommitLeaseLost})
	}

	connector, err := w.syncTarget(ctx, workspace)
	if err != nil {
		return nil, err
	}

	result := &SyncResult{Changes: []SyncChange{}}
	if connector == nil {
		return result, nil
	}

	result.Enabled = true

	location, err := w.Store.GetStorage(ctx, workspace.StorageID)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	manifest, err := w.Manifest(ctx, workspace)
	if err != nil {
		return nil, err
	}

	objects, err := connector.Scan(ctx, workspace.StoragePrefix())
	if err != nil {
		return nil, errors.WithStack(err)
	}

	remote, refused := filesOf(objects, workspace, manifest)

	for _, p := range refused {
		result.Skipped = append(result.Skipped, SyncSkipped{Path: p, Reason: "name"})
	}

	list, err := w.Store.ListSyncEntries(ctx, workspace.ID)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	entries := make(map[string]model.WorkspaceSyncEntry, len(list))
	for _, entry := range list {
		entries[entry.Path] = entry
	}

	// The removals first: the guard holds everything back before anything
	// is read.
	var (
		removed []SyncChange
		dropped []string
	)

	// A name of the folder the workspace cannot tell apart is there, not
	// removed.
	refusedSet := setOf(refused)

	for p, entry := range entries {
		if _, present := remote[p]; present || refusedSet[p] {
			continue
		}

		file, inManifest := manifest[p]

		switch {
		case !inManifest || file.Dir:
			dropped = append(dropped, p)
		case file.SHA256 == entry.SHA256:
			removed = append(removed, SyncChange{Path: p, Removed: true})
		}
		// Changed in lightness since: it goes back to the folder.
	}

	files := 0
	for _, file := range manifest {
		if !file.Dir {
			files++
		}
	}

	// The folder holds the contents lightness keeps, whatever the person
	// removed. With nothing at all, it is the folder that is missing: moved, or
	// not shown yet by a service whose listings are late.
	missing := len(objects) == 0 && len(removed) > 0
	mass := len(removed) >= massRemovalCount && len(removed)*massRemovalShare >= files

	if !confirmRemovals && (missing || mass) {
		// Nothing is handed, nor recorded: the next synchronisation finds
		// the same.
		result.Removals, result.Files = len(removed), files

		return result, nil
	}

	result.Changes = append(result.Changes, removed...)

	// The workspace once these removals are applied: a file of the folder
	// that replaced a removed one, or the directory it was in, clashes
	// with nothing.
	prospective := make(model.Manifest, len(manifest))
	for p, file := range manifest {
		prospective[p] = file
	}

	for _, change := range removed {
		delete(prospective, change.Path)
	}

	// A directory emptied by the removals goes too, the deepest first: its
	// parent then sees it gone.
	var emptied []string
	for _, change := range removed {
		emptied = append(emptied, model.FolderAncestors(change.Path)...)
	}

	sort.Slice(emptied, func(i, j int) bool { return strings.Count(emptied[i], "/") > strings.Count(emptied[j], "/") })

	for _, ancestor := range emptied {
		if file, ok := prospective[ancestor]; ok && file.Dir && !holdsPaths(prospective, ancestor) {
			delete(prospective, ancestor)
		}
	}

	maxBytes := principal.Policies.Limits().MaxFileBytes
	taken := map[string]bool{}
	// A copy never takes the name of a file or a directory of either side,
	// and the workspace must be able to hold it.
	free := func(candidate string) bool {
		_, inManifest := manifest[candidate]
		_, inFolder := remote[candidate]
		if inManifest || inFolder || taken[candidate] || kindClash(manifest, candidate) || holdsFiles(remote, candidate) {
			return false
		}

		_, err := NormalizePath(candidate)

		return err == nil && len(workspace.FileKey(candidate)) <= maxKeyBytes
	}

	var updates []model.WorkspaceSyncEntry

	paths := make([]string, 0, len(remote))
	remoteDirs := map[string]bool{}

	for p := range remote {
		paths = append(paths, p)

		for _, ancestor := range model.FolderAncestors(p) {
			remoteDirs[ancestor] = true
		}
	}
	sort.Strings(paths)

	for _, p := range paths {
		object := remote[p]
		entry, known := entries[p]

		if known && object.Tag == entry.Tag {
			continue
		}

		if maxBytes > 0 && object.Size > maxBytes {
			result.Skipped = append(result.Skipped, SyncSkipped{Path: p, Reason: "too_large"})

			continue
		}

		// A path is a file or a directory, on both sides: a bucket that
		// holds an object p next to objects under p/ gives neither.
		if kindClash(prospective, p) || remoteDirs[p] || hasFileAncestor(remote, p) {
			result.Skipped = append(result.Skipped, SyncSkipped{Path: p, Reason: "kind"})

			continue
		}

		// rehand hands again a change handed already and not published
		// yet, apart when lightness changed the path since, or put
		// something else where its copy was going. It tells whether the
		// entry changed, and false for ok when no name is free.
		rehand := func(entry *model.WorkspaceSyncEntry) (changed, ok bool) {
			file, held := manifest[landing(*entry)]

			// The caller saw the change had not landed: a copy path held
			// in the workspace holds something newer, and one the folder
			// or another change of this synchronisation took since is not
			// free either.
			_, inFolder := remote[landing(*entry)]
			occupied := entry.Landed != "" && (held || inFolder || taken[entry.Landed] ||
				kindClash(manifest, entry.Landed) || holdsFiles(remote, entry.Landed))
			if entry.Landed == "" {
				occupied = held && !file.Dir && file.SHA256 != entry.SHA256
			}

			if occupied {
				copyPath, found := conflictPath(p, location.Name, free)
				if !found {
					result.Skipped = append(result.Skipped, SyncSkipped{Path: p, Reason: "name"})

					return false, false
				}

				entry.Landed = copyPath
				changed = true
			}

			result.Changes = append(result.Changes, handed(*entry, object.Size))
			taken[landing(*entry)] = true

			return changed, true
		}

		if known && entry.SeenTag != "" && object.Tag == entry.SeenTag {
			if w.landed(manifest, entry) {
				continue
			}

			if changed, _ := rehand(&entry); changed {
				entry.UpdatedAt = w.now()
				updates = append(updates, entry)
			}

			continue
		}


		sha, err := w.importFile(ctx, connector, workspace, object.Key, maxBytes)
		if errors.Is(err, errTooLarge) {
			result.Skipped = append(result.Skipped, SyncSkipped{Path: p, Reason: "too_large"})

			continue
		}
		if err != nil {
			// The others come back; this one is tried again next time.
			slog.Warn("could not read a file of the folder of a workspace", slog.String("workspace", workspace.ID), slog.String("error", err.Error()))
			result.Skipped = append(result.Skipped, SyncSkipped{Path: p, Reason: "unreadable"})

			continue
		}

		file, inManifest := manifest[p]
		inManifest = inManifest && !file.Dir

		entry.WorkspaceID, entry.Path, entry.UpdatedAt = workspace.ID, p, w.now()

		switch {
		case inManifest && file.SHA256 == sha:
			// The same content on both sides.
			entry.SHA256, entry.Tag = sha, object.Tag
			entry.SeenTag, entry.SeenSHA256, entry.Landed = "", "", ""
		case known && entry.SeenSHA256 == sha:
			// The content handed before, under another tag: handed again
			// where it was going.
			entry.SeenTag = object.Tag
			if w.landed(manifest, entry) {
				break
			}

			if _, ok := rehand(&entry); !ok {
				continue
			}
		case known && entry.SHA256 == sha:
			// Back to the agreed content, or only the tag moved: a change
			// handed before is moot, and one of lightness is written next.
			entry.Tag = object.Tag
			entry.SeenTag, entry.SeenSHA256, entry.Landed = "", "", ""
		case inManifest && (!known || file.SHA256 != entry.SHA256):
			// Changed on both sides: the version of the folder lands apart.
			copyPath, ok := conflictPath(p, location.Name, free)
			if !ok {
				result.Skipped = append(result.Skipped, SyncSkipped{Path: p, Reason: "name"})

				continue
			}

			taken[copyPath] = true
			entry.SeenTag, entry.SeenSHA256, entry.Landed = object.Tag, sha, copyPath
			result.Changes = append(result.Changes, SyncChange{Path: copyPath, SHA256: sha, Size: object.Size, ConflictOf: p})
		default:
			// New in the folder, changed there only, or changed there
			// after a removal in lightness, which it undoes.
			entry.SeenTag, entry.SeenSHA256, entry.Landed = object.Tag, sha, ""
			taken[p] = true
			result.Changes = append(result.Changes, SyncChange{Path: p, SHA256: sha, Size: object.Size})
		}

		updates = append(updates, entry)
	}

	// The removals first: a file of the folder may take the place of a
	// directory it removed.
	sort.SliceStable(result.Changes, func(i, j int) bool {
		a, b := result.Changes[i], result.Changes[j]
		if a.Removed != b.Removed {
			return a.Removed
		}

		return a.Path < b.Path
	})

	if err := w.Store.SaveSyncEntries(ctx, updates); err != nil {
		return nil, errors.WithStack(err)
	}

	if err := w.Store.DeleteSyncEntries(ctx, workspace.ID, dropped); err != nil {
		return nil, errors.WithStack(err)
	}

	// The folder catches up with the workspace too: a location whose
	// readable files were just turned on gets its files without waiting
	// for a publication.
	w.schedulePush(workspace.ID)

	return result, nil
}

func landing(entry model.WorkspaceSyncEntry) string {
	if entry.Landed != "" {
		return entry.Landed
	}

	return entry.Path
}

// handed is the change an entry saw and handed before.
func handed(entry model.WorkspaceSyncEntry, size int64) SyncChange {
	change := SyncChange{Path: landing(entry), SHA256: entry.SeenSHA256, Size: size}
	if entry.Landed != "" {
		change.ConflictOf = entry.Path
	}

	return change
}

// importFile stores the content of a file of the folder by its digest, so
// the browser reads it as any other content of the workspace.
// A content of the folder may be bigger than the size its location gave:
// it is read up to the limit, never past it.
func (w *Workspaces) importFile(ctx context.Context, connector port.Connector, workspace *model.Workspace, key string, limit int64) (string, error) {
	reader, err := connector.Read(ctx, key)
	if err != nil {
		return "", errors.WithStack(err)
	}
	defer reader.Close()

	var source io.Reader = reader
	if limit > 0 {
		source = io.LimitReader(reader, limit+1)
	}

	hash := sha256.New()
	counted := &countingWriter{}
	staging := workspace.StagingKey("sync-" + uuid.NewString())

	if err := connector.WriteProvisional(ctx, staging, io.TeeReader(source, io.MultiWriter(hash, counted))); err != nil {
		dropStaging(ctx, connector, staging)

		return "", errors.WithStack(err)
	}

	if limit > 0 && counted.n > limit {
		dropStaging(ctx, connector, staging)

		return "", errors.WithStack(errTooLarge)
	}

	sha := hex.EncodeToString(hash.Sum(nil))

	if err := connector.Commit(ctx, staging, workspace.ObjectKey(sha)); err != nil {
		dropStaging(ctx, connector, staging)

		return "", errors.WithStack(err)
	}

	return sha, nil
}

// conflictPath is where the version of the folder of a file changed on both
// sides lands: "notes/a (Nextcloud).md", numbered when free says the name
// is taken. It gives up, with false, when no name is free.
func conflictPath(p, locationName string, free func(string) bool) (string, bool) {
	label := strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r < 0x20 || r == 0x7f {
			return -1
		}

		return r
	}, strings.TrimSpace(locationName))
	if label == "" {
		label = "dossier"
	}

	// The label holds 64 bytes: with an extension of 32 at most, the base
	// keeps room.
	for len(label) > 64 {
		_, size := utf8.DecodeLastRuneInString(label)
		label = label[:len(label)-max(size, 1)]
	}

	dir, name := path.Split(p)
	ext := path.Ext(name)
	base := strings.TrimSuffix(name, ext)

	if base == "" || len(ext) > 32 {
		// A name like ".env", or one whose "extension" is no extension:
		// the suffix follows it.
		base, ext = name, ""
	}

	for n := 1; n <= 100; n++ {
		suffix := " (" + label + ")"
		if n > 1 {
			suffix = " (" + label + " " + strconv.Itoa(n) + ")"
		}

		// A name holds 255 bytes: the base gives way to the suffix.
		// The extension holds 32 bytes at most and the label 255: room
		// may still run out, and the base is then left empty.
		room := max(255-len(suffix)-len(ext), 0)
		trimmed := base
		for len(trimmed) > room {
			_, size := utf8.DecodeLastRuneInString(trimmed)
			trimmed = trimmed[:len(trimmed)-max(size, 1)]
		}

		candidate := dir + trimmed + suffix + ext
		if free(candidate) {
			return candidate, true
		}
	}

	return "", false
}

// handedBySync tells whether a synchronisation handed a content to the
// browser that the workspace does not publish yet.
func (w *Workspaces) handedBySync(ctx context.Context, workspaceID, sha string) (bool, error) {
	handed, err := w.Store.SyncContentHanded(ctx, workspaceID, sha)

	return handed, errors.WithStack(err)
}

// FolderError refuses the sub-folder asked for a new workspace. It is an
// invalid input.
type FolderError struct {
	// Inside is a folder inside the folder of another workspace, or one
	// that holds it; otherwise it cannot be made into a path.
	Inside bool
}

func (e *FolderError) Error() string {
	if e.Inside {
		return "the folder overlaps the folder of another workspace"
	}

	return "invalid workspace folder"
}

func (e *FolderError) Unwrap() error {
	return port.ErrInvalid
}

// kindClash tells a file of the folder that the workspace holds as a
// directory, or under a path the workspace holds as a file.
func kindClash(manifest model.Manifest, p string) bool {
	if file, ok := manifest[p]; ok && file.Dir {
		return true
	}

	for _, ancestor := range model.FolderAncestors(p) {
		if file, ok := manifest[ancestor]; ok && !file.Dir {
			return true
		}
	}

	prefix := p + "/"
	for other := range manifest {
		if strings.HasPrefix(other, prefix) {
			return true
		}
	}

	return false
}

func setOf(values []string) map[string]bool {
	set := make(map[string]bool, len(values))
	for _, value := range values {
		set[value] = true
	}

	return set
}

// holdsPaths tells whether the manifest has anything under the directory p.
func holdsPaths(manifest model.Manifest, p string) bool {
	prefix := p + "/"
	for other := range manifest {
		if strings.HasPrefix(other, prefix) {
			return true
		}
	}

	return false
}

// hasFileAncestor tells whether a directory above p is a file of the folder.
func hasFileAncestor(remote map[string]port.ObjectInfo, p string) bool {
	for _, ancestor := range model.FolderAncestors(p) {
		if _, ok := remote[ancestor]; ok {
			return true
		}
	}

	return false
}

// holdsFiles tells whether the folder has a file under the directory p.
func holdsFiles(remote map[string]port.ObjectInfo, p string) bool {
	prefix := p + "/"
	for other := range remote {
		if strings.HasPrefix(other, prefix) {
			return true
		}
	}

	return false
}

// errTooLarge is a content of the folder past the size limit of a file.
var errTooLarge = errors.New("file too large")

type countingWriter struct{ n int64 }

func (c *countingWriter) Write(p []byte) (int, error) {
	c.n += int64(len(p))

	return len(p), nil
}

// holds tells whether the key of the folder holds the content with this
// digest.
func (w *Workspaces) holds(ctx context.Context, connector port.Connector, key, sha string) bool {
	reader, err := connector.Read(ctx, key)
	if err != nil {
		return false
	}
	defer reader.Close()

	hash := sha256.New()
	if _, err := io.Copy(hash, reader); err != nil {
		return false
	}

	return hex.EncodeToString(hash.Sum(nil)) == sha
}
