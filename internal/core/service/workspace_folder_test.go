package service_test

import (
	"context"
	"errors"
	"io"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
)

// readable turns on the readable files of the location of the fixture.
func (f *wsFixture) readable() {
	f.t.Helper()

	f.storage.ReadableFiles = true
	if err := f.store.SaveStorage(context.Background(), f.storage); err != nil {
		f.t.Fatalf("%+v", err)
	}
}

// publish commits upserts and removals under a lease of its own, then waits
// for the folder to be written.
func (f *wsFixture) publish(p *service.Principal, workspaceID string, upserts []model.Upsert, removed ...string) {
	f.t.Helper()

	ctx := context.Background()

	workspace, err := f.service.Get(ctx, p, workspaceID)
	if err != nil {
		f.t.Fatalf("%+v", err)
	}

	lease := f.lease(p, workspaceID, "tab", true)

	batch := model.Batch{OperationID: "op-" + time.Now().Format("150405.000000000"), BaseRevision: workspace.Revision, LeaseEpoch: lease.Epoch, Upserts: upserts}
	for _, path := range removed {
		batch.Removed = append(batch.Removed, model.Removal{Path: path, Origin: model.OriginHuman})
	}

	if _, err := f.service.Commit(ctx, p, workspaceID, batch); err != nil {
		f.t.Fatalf("%+v", err)
	}

	f.service.WaitFolders()
}

// inFolder reads a file of the folder of a workspace, "" with false when it
// is absent.
func (f *wsFixture) inFolder(workspace *model.Workspace, path string) (string, bool) {
	f.t.Helper()

	reader, err := f.faulty.Read(context.Background(), workspace.FileKey(path))
	if errors.Is(err, port.ErrNotFound) {
		return "", false
	}
	if err != nil {
		f.t.Fatalf("%+v", err)
	}
	defer reader.Close()

	data, err := io.ReadAll(reader)
	if err != nil {
		f.t.Fatalf("%+v", err)
	}

	return string(data), true
}

// handWrite changes a file in the folder, as a person would in Nextcloud.
func (f *wsFixture) handWrite(workspace *model.Workspace, path, content string) {
	f.t.Helper()

	ctx := context.Background()
	staging := workspace.StagingKey("hand")

	// A later date than the write of lightness, for the local disk.
	time.Sleep(20 * time.Millisecond)

	if err := f.faulty.WriteProvisional(ctx, staging, strings.NewReader(content)); err != nil {
		f.t.Fatalf("%+v", err)
	}
	if err := f.faulty.Commit(ctx, staging, workspace.FileKey(path)); err != nil {
		f.t.Fatalf("%+v", err)
	}
}

func (f *wsFixture) createIn(p *service.Principal, name, folder string) *model.Workspace {
	f.t.Helper()

	created, err := f.service.Create(context.Background(), p, service.CreateRequest{Name: name, StorageID: f.storage.ID, Folder: folder})
	if err != nil {
		f.t.Fatalf("%+v", err)
	}

	f.service.WaitFolders()

	return created.Workspace
}

// D-01.
func TestD01_FolderNamedAfterTheWorkspace(t *testing.T) {
	f := newWorkspaces(t)

	first := f.createIn(f.alice, "Rapport annuel 2026", "Clients/Été")
	second := f.createIn(f.alice, "Rapport annuel 2026", "Clients/Été")

	pattern := regexp.MustCompile(`^clients/ete/rapport-annuel-2026-[a-z0-9]{6}$`)
	if !pattern.MatchString(first.FolderName()) || !pattern.MatchString(second.FolderName()) {
		t.Fatalf("unexpected folders %q and %q", first.FolderName(), second.FolderName())
	}

	if first.FolderName() == second.FolderName() {
		t.Fatalf("two workspaces share a folder")
	}

	// The contents are in the folder of lightness, inside the folder.
	keys, err := f.faulty.List(context.Background(), first.StoragePrefix())
	if err != nil {
		t.Fatalf("%+v", err)
	}

	for _, key := range keys {
		if !strings.HasPrefix(key, first.StoragePrefix()+model.DataFolder+"/") {
			t.Errorf("a key outside the folder of lightness: %s", key)
		}
	}
}

// D-09.
func TestD09_SubFolderRefused(t *testing.T) {
	f := newWorkspaces(t)

	for _, folder := range []string{"../x", "/x", "a/!!!"} {
		_, err := f.service.Create(context.Background(), f.alice, service.CreateRequest{Name: "W", StorageID: f.storage.ID, Folder: folder})
		if !errors.Is(err, port.ErrInvalid) {
			t.Errorf("folder %q: expected ErrInvalid, got %v", folder, err)
		}
	}
}

// D-02.
func TestD02_FilesWrittenUnderTheirNames(t *testing.T) {
	f := newWorkspaces(t)
	f.readable()

	workspace := f.createIn(f.alice, "Notes", "")

	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, "notes/réunion du 3.md", "# Réunion", model.OriginHuman)})

	if got, ok := f.inFolder(workspace, "notes/réunion du 3.md"); !ok || got != "# Réunion" {
		t.Fatalf("the file is not in the folder: %q, %v", got, ok)
	}

	// Renamed: the folder follows.
	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, "notes/réunion du 4.md", "# Réunion", model.OriginHuman)}, "notes/réunion du 3.md")

	if _, ok := f.inFolder(workspace, "notes/réunion du 3.md"); ok {
		t.Errorf("the old name stayed in the folder")
	}
	if got, ok := f.inFolder(workspace, "notes/réunion du 4.md"); !ok || got != "# Réunion" {
		t.Errorf("the new name is not in the folder: %q, %v", got, ok)
	}

	// Changed, then removed.
	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, "notes/réunion du 4.md", "# Réunion, suite", model.OriginHuman)})

	if got, _ := f.inFolder(workspace, "notes/réunion du 4.md"); got != "# Réunion, suite" {
		t.Errorf("the change is not in the folder: %q", got)
	}

	f.publish(f.alice, workspace.ID, nil, "notes")

	if _, ok := f.inFolder(workspace, "notes/réunion du 4.md"); ok {
		t.Errorf("the removed file stayed in the folder")
	}
}

// D-03, the side of lightness: a change of the folder is never written
// over, and a file added by hand is never removed.
func TestD03_FolderChangesAreNotOverwritten(t *testing.T) {
	f := newWorkspaces(t)
	f.readable()

	workspace := f.createIn(f.alice, "Notes", "")

	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, "a.md", "lightness 1", model.OriginHuman)})

	f.handWrite(workspace, "a.md", "nextcloud")
	f.handWrite(workspace, "ajout.md", "à la main")

	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, "a.md", "lightness 2", model.OriginHuman)})

	if got, _ := f.inFolder(workspace, "a.md"); got != "nextcloud" {
		t.Errorf("a change of the folder was written over: %q", got)
	}
	if got, ok := f.inFolder(workspace, "ajout.md"); !ok || got != "à la main" {
		t.Errorf("a file added by hand was touched: %q, %v", got, ok)
	}

	// Removing a path in lightness leaves a file it never wrote.
	f.publish(f.alice, workspace.ID, nil, "a.md")

	if got, _ := f.inFolder(workspace, "a.md"); got != "nextcloud" {
		t.Errorf("a file changed in the folder was removed: %q", got)
	}
}

// D-06.
func TestD06_WriteCatchesUp(t *testing.T) {
	f := newWorkspaces(t)
	f.readable()

	workspace := f.createIn(f.alice, "Notes", "")

	f.faulty.SetFail(func(op, key string) bool { return op == "commit" && key == workspace.FileKey("a.md") })

	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, "a.md", "contenu", model.OriginHuman)})

	if _, ok := f.inFolder(workspace, "a.md"); ok {
		t.Fatalf("the injected failure did not stop the write")
	}

	f.faulty.SetFail(nil)

	if err := f.service.ResumeFolders(context.Background()); err != nil {
		t.Fatalf("%+v", err)
	}
	f.service.WaitFolders()

	if got, ok := f.inFolder(workspace, "a.md"); !ok || got != "contenu" {
		t.Errorf("the write did not catch up: %q, %v", got, ok)
	}
}

// D-07.
func TestD07_ReservedPath(t *testing.T) {
	f := newWorkspaces(t)
	workspace := f.createIn(f.alice, "Notes", "")

	lease := f.lease(f.alice, workspace.ID, "tab", false)
	upsert := f.upload(f.alice, workspace.ID, ".lightness/objects/x", "x", model.OriginHuman)

	_, err := f.service.Commit(context.Background(), f.alice, workspace.ID, model.Batch{OperationID: "op", BaseRevision: 1, LeaseEpoch: lease.Epoch, Upserts: []model.Upsert{upsert}})
	if commitCode(err) != service.CommitInvalidPath {
		t.Fatalf("expected an invalid path, got %v", err)
	}
}

// D-08.
func TestD08_WorkspaceWithoutAFolder(t *testing.T) {
	f := newWorkspaces(t)
	f.readable()
	ctx := context.Background()

	legacy := &model.Workspace{ID: "ancien", OwnerID: f.alice.User.ID, Name: "Ancien", StorageID: f.storage.ID, Status: model.WorkspaceActive, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := f.store.CreateWorkspace(ctx, legacy); err != nil {
		t.Fatalf("%+v", err)
	}

	lease := f.lease(f.alice, legacy.ID, "tab", false)
	upsert := f.upload(f.alice, legacy.ID, "a.md", "ancien", model.OriginHuman)

	if _, err := f.service.Commit(ctx, f.alice, legacy.ID, model.Batch{OperationID: "op", LeaseEpoch: lease.Epoch, Upserts: []model.Upsert{upsert}}); err != nil {
		t.Fatalf("%+v", err)
	}
	f.service.WaitFolders()

	if _, err := f.faulty.Stat(ctx, "ws/ancien/objects/"+digest("ancien")); err != nil {
		t.Errorf("the content is not under ws/<id>/: %v", err)
	}

	keys, _ := f.faulty.List(ctx, "ws/ancien/")
	for _, key := range keys {
		if strings.HasSuffix(key, "/a.md") {
			t.Errorf("a workspace without a folder got a readable file: %s", key)
		}
	}
}
