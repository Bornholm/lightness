package service

import (
	"context"
	"log/slog"
	"strings"
	"sync"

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
	wg      sync.WaitGroup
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
	}

	if r.running[workspaceID] {
		r.again[workspaceID] = true
		r.mu.Unlock()

		return
	}

	r.running[workspaceID] = true
	r.wg.Add(1)
	r.mu.Unlock()

	go func() {
		defer r.wg.Done()

		for {
			if err := w.PushFolder(context.Background(), workspaceID); err != nil {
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

// WaitFolders waits for the writes to the folders under way.
func (w *Workspaces) WaitFolders() {
	w.folders.wg.Wait()
}

// ResumeFolders writes the folder of every active workspace that has one,
// at startup: a write that a restart or an unreachable location cut short
// catches up.
func (w *Workspaces) ResumeFolders(ctx context.Context) error {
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
// workspace could not hold is left out.
func folderFiles(ctx context.Context, connector port.Connector, workspace *model.Workspace) (map[string]port.ObjectInfo, error) {
	objects, err := connector.Scan(ctx, workspace.StoragePrefix())
	if err != nil {
		return nil, errors.WithStack(err)
	}

	files := make(map[string]port.ObjectInfo, len(objects))

	for _, object := range objects {
		p := strings.TrimPrefix(object.Key, workspace.StoragePrefix())
		if workspace.Reserved(p) {
			continue
		}

		// A name written by a Mac comes decomposed: the workspace knows it
		// composed.
		p = norm.NFC.String(p)

		if _, err := NormalizePath(p); err != nil {
			continue
		}

		// The key stays the one of the location, decomposed or not.
		files[p] = object
	}

	return files, nil
}

// syncTarget opens the connector of a workspace whose files are synchronised
// with its folder, or returns nil when they are not.
func (w *Workspaces) syncTarget(ctx context.Context, workspace *model.Workspace) (port.Connector, error) {
	if workspace.FolderName() == "" || workspace.Status != model.WorkspaceActive {
		return nil, nil
	}

	connector, location, err := w.connector(ctx, workspace.StorageID, workspace.OwnerID)
	if err != nil {
		return nil, err
	}

	if !location.ReadableFiles {
		return nil, nil
	}

	return connector, nil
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

	remote, err := folderFiles(ctx, connector, workspace)
	if err != nil {
		return err
	}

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
	)

	for p, file := range manifest {
		if file.Dir {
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

	for p, entry := range entries {
		if file, ok := manifest[p]; ok && !file.Dir {
			continue
		}

		object, present := remote[p]

		switch {
		case !present:
			removed = append(removed, p)
		case object.Tag == entry.Tag, entry.SeenTag != "" && object.Tag == entry.SeenTag && w.landed(manifest, entry):
			if err := connector.Delete(ctx, object.Key); err != nil {
				return errors.WithStack(err)
			}

			removed = append(removed, p)
		}
	}

	for _, p := range writes {
		if err := w.writeFile(ctx, connector, workspace, p, manifest[p].SHA256); err != nil {
			return err
		}
	}

	if len(writes) > 0 {
		// The tags the location gave the files just written. A change made
		// in the folder in between would pass for this write: the window
		// is the time of one scan.
		after, err := folderFiles(ctx, connector, workspace)
		if err != nil {
			return err
		}

		for _, p := range writes {
			if object, ok := after[p]; ok {
				agreed = append(agreed, model.WorkspaceSyncEntry{WorkspaceID: workspace.ID, Path: p, SHA256: manifest[p].SHA256, Tag: object.Tag, UpdatedAt: w.now()})
			}
		}
	}

	if err := w.Store.SaveSyncEntries(ctx, agreed); err != nil {
		return errors.WithStack(err)
	}

	return errors.WithStack(w.Store.DeleteSyncEntries(ctx, workspace.ID, removed))
}

// landed tells whether the change of the folder an entry saw is in the
// published revision, at its path or at the copy of a conflict.
func (w *Workspaces) landed(manifest model.Manifest, entry model.WorkspaceSyncEntry) bool {
	landed := entry.Landed
	if landed == "" {
		landed = entry.Path
	}

	file, ok := manifest[landed]

	return ok && !file.Dir && file.SHA256 == entry.SeenSHA256
}

// writeFile copies a content of the workspace to its real name, through a
// provisional key of its own: the staging key of the digest belongs to the
// batches.
func (w *Workspaces) writeFile(ctx context.Context, connector port.Connector, workspace *model.Workspace, p, sha string) error {
	reader, err := connector.Read(ctx, workspace.ObjectKey(sha))
	if err != nil {
		return errors.WithStack(err)
	}
	defer reader.Close()

	staging := workspace.StagingKey("file-" + uuid.NewString())

	if err := connector.WriteProvisional(ctx, staging, reader); err != nil {
		_ = connector.Delete(context.WithoutCancel(ctx), staging)

		return errors.WithStack(err)
	}

	if err := connector.Commit(ctx, staging, workspace.FileKey(p)); err != nil {
		_ = connector.Delete(context.WithoutCancel(ctx), staging)

		return errors.WithStack(err)
	}

	return nil
}
