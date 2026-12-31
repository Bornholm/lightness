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

	for _, folder := range []string{"../x", "/x", "a/!!!", "ws/x", "KB"} {
		_, err := f.service.Create(context.Background(), f.alice, service.CreateRequest{Name: "W", StorageID: f.storage.ID, Folder: folder})
		if !errors.Is(err, port.ErrInvalid) {
			t.Errorf("folder %q: expected ErrInvalid, got %v", folder, err)
		}
	}
}

// A workspace never goes inside the folder of another: its files would
// come back in the other one, and the removal of the other one would take
// them.
func TestD09_NoFolderInsideAnother(t *testing.T) {
	f := newWorkspaces(t)

	outer := f.createIn(f.alice, "Dehors", "équipe")

	for _, folder := range []string{outer.FolderName(), outer.FolderName() + "/sous/dossier"} {
		_, err := f.service.Create(context.Background(), f.bob, service.CreateRequest{Name: "Dedans", StorageID: f.storage.ID, Folder: folder})

		var folderErr *service.FolderError
		if !errors.As(err, &folderErr) || !folderErr.Inside || !errors.Is(err, port.ErrInvalid) {
			t.Errorf("folder %q: expected a folder inside another, got %v", folder, err)
		}
	}

	// The same parent folder is fine.
	f.createIn(f.bob, "À côté", "équipe")

	// Once deleted, its folder is free again.
	if err := f.service.Delete(context.Background(), f.alice, outer.ID, outer.Name); err != nil {
		t.Fatalf("%+v", err)
	}

	f.createIn(f.bob, "Dedans", outer.FolderName())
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

	f.publish(f.alice, workspace.ID, []model.Upsert{
		f.upload(f.alice, workspace.ID, "a.md", "contenu", model.OriginHuman),
		f.upload(f.alice, workspace.ID, "b.md", "autre", model.OriginHuman),
	})

	if _, ok := f.inFolder(workspace, "a.md"); ok {
		t.Fatalf("the injected failure did not stop the write")
	}

	// One file that fails does not hold back the others.
	if got, ok := f.inFolder(workspace, "b.md"); !ok || got != "autre" {
		t.Errorf("the other file was not written: %q, %v", got, ok)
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

// syncOnly asks for the changes of the folder, as the tab that holds the
// lease, and applies nothing.
func (f *wsFixture) syncOnly(p *service.Principal, workspaceID string, confirm bool) *service.SyncResult {
	f.t.Helper()

	lease := f.lease(p, workspaceID, "tab", true)

	result, err := f.service.SyncFolder(context.Background(), p, workspaceID, "tab", lease.Epoch, confirm)
	if err != nil {
		f.t.Fatalf("%+v", err)
	}

	return result
}

// sync plays the browser: it asks for the changes of the folder, applies
// them and publishes them with the origin sync.
func (f *wsFixture) sync(p *service.Principal, workspaceID string, confirm bool) *service.SyncResult {
	f.t.Helper()

	result := f.syncOnly(p, workspaceID, confirm)

	if result.Suspended() || len(result.Changes) == 0 {
		return result
	}

	var (
		upserts []model.Upsert
		removed []string
	)

	for _, change := range result.Changes {
		if change.Removed {
			removed = append(removed, change.Path)

			continue
		}

		upserts = append(upserts, model.Upsert{Path: change.Path, SHA256: change.SHA256, Size: change.Size, Origin: model.OriginSync})
	}

	f.publish(p, workspaceID, upserts, removed...)

	return result
}

// D-03, from the folder.
func TestD03_ChangesComeBack(t *testing.T) {
	f := newWorkspaces(t)
	f.readable()

	workspace := f.createIn(f.alice, "Notes", "")
	f.publish(f.alice, workspace.ID, []model.Upsert{
		f.upload(f.alice, workspace.ID, "a.md", "a1", model.OriginHuman),
		f.upload(f.alice, workspace.ID, "b.md", "b1", model.OriginHuman),
	})

	// Nothing changed: nothing to apply.
	if result := f.sync(f.alice, workspace.ID, false); !result.Enabled || len(result.Changes) != 0 {
		t.Fatalf("unexpected changes %+v", result)
	}

	f.handWrite(workspace, "a.md", "a2 de Nextcloud")
	f.handWrite(workspace, "dossier/nouveau é.md", "nouveau")
	if err := f.faulty.Delete(context.Background(), workspace.FileKey("b.md")); err != nil {
		t.Fatalf("%+v", err)
	}

	result := f.sync(f.alice, workspace.ID, false)
	if len(result.Changes) != 3 {
		t.Fatalf("unexpected changes %+v", result.Changes)
	}

	files := f.files(f.alice, workspace.ID)
	if files["a.md"].SHA256 != digest("a2 de Nextcloud") || files["dossier/nouveau é.md"].SHA256 != digest("nouveau") {
		t.Errorf("the changes of the folder did not come back: %+v", files)
	}
	if _, ok := files["b.md"]; ok {
		t.Errorf("the file removed from the folder stayed")
	}

	// Both sides agree now: the next synchronisation finds nothing, and the
	// write that followed the publication changed nothing in the folder.
	if result := f.sync(f.alice, workspace.ID, false); len(result.Changes) != 0 {
		t.Errorf("a second synchronisation found %+v", result.Changes)
	}
	if got, _ := f.inFolder(workspace, "a.md"); got != "a2 de Nextcloud" {
		t.Errorf("the folder changed: %q", got)
	}

	// A change of lightness afterwards reaches the folder again.
	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, "a.md", "a3", model.OriginHuman)})
	if got, _ := f.inFolder(workspace, "a.md"); got != "a3" {
		t.Errorf("a change of lightness did not reach the folder: %q", got)
	}
}

// D-04.
func TestD04_Conflict(t *testing.T) {
	f := newWorkspaces(t)
	f.readable()
	f.storage.Name = "Nextcloud"
	if err := f.store.SaveStorage(context.Background(), f.storage); err != nil {
		t.Fatalf("%+v", err)
	}

	workspace := f.createIn(f.alice, "Notes", "")
	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, "notes/a.md", "base", model.OriginHuman)})

	// Changed on both sides.
	f.handWrite(workspace, "notes/a.md", "version Nextcloud")
	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, "notes/a.md", "version lightness", model.OriginHuman)})

	if got, _ := f.inFolder(workspace, "notes/a.md"); got != "version Nextcloud" {
		t.Fatalf("the folder was written over before the synchronisation: %q", got)
	}

	result := f.sync(f.alice, workspace.ID, false)
	if len(result.Changes) != 1 || result.Changes[0].Path != "notes/a (Nextcloud).md" || result.Changes[0].ConflictOf != "notes/a.md" {
		t.Fatalf("unexpected changes %+v", result.Changes)
	}

	files := f.files(f.alice, workspace.ID)
	if files["notes/a.md"].SHA256 != digest("version lightness") || files["notes/a (Nextcloud).md"].SHA256 != digest("version Nextcloud") {
		t.Errorf("unexpected files %+v", files)
	}

	// Both versions are in the folder, nothing lost.
	if got, _ := f.inFolder(workspace, "notes/a.md"); got != "version lightness" {
		t.Errorf("the path did not take the version of lightness: %q", got)
	}
	if got, _ := f.inFolder(workspace, "notes/a (Nextcloud).md"); got != "version Nextcloud" {
		t.Errorf("the copy is not in the folder: %q", got)
	}

	if result := f.sync(f.alice, workspace.ID, false); len(result.Changes) != 0 {
		t.Errorf("the conflict came back: %+v", result.Changes)
	}

	// A new file with the same name on both sides is a conflict too.
	f.handWrite(workspace, "b.md", "b Nextcloud")
	lease := f.lease(f.alice, workspace.ID, "tab", true)
	current, _ := f.service.Get(context.Background(), f.alice, workspace.ID)
	// Published while the write to the folder is held back.
	f.faulty.SetFail(func(op, key string) bool { return op == "commit" && key == workspace.FileKey("b.md") })
	if _, err := f.service.Commit(context.Background(), f.alice, workspace.ID, model.Batch{OperationID: "b", BaseRevision: current.Revision, LeaseEpoch: lease.Epoch,
		Upserts: []model.Upsert{f.upload(f.alice, workspace.ID, "b.md", "b lightness", model.OriginHuman)}}); err != nil {
		t.Fatalf("%+v", err)
	}
	f.service.WaitFolders()
	f.faulty.SetFail(nil)

	result = f.sync(f.alice, workspace.ID, false)
	if len(result.Changes) != 1 || result.Changes[0].Path != "b (Nextcloud).md" {
		t.Fatalf("unexpected changes %+v", result.Changes)
	}
	if got, _ := f.inFolder(workspace, "b.md"); got != "b lightness" {
		t.Errorf("unexpected folder content %q", got)
	}
}

// A folder with nothing in it, not even what lightness keeps there, is missing:
// a service may be late to list it. Even one file waits for a confirmation.
func TestD05_FolderMissing(t *testing.T) {
	f := newWorkspaces(t)
	f.readable()

	workspace := f.createIn(f.alice, "Notes", "")
	f.publish(f.alice, workspace.ID, []model.Upsert{
		f.upload(f.alice, workspace.ID, "a.md", "a", model.OriginHuman),
		f.upload(f.alice, workspace.ID, "b.md", "b", model.OriginHuman),
	})

	// A file removed by hand goes without a question.
	if err := f.faulty.Delete(t.Context(), workspace.FileKey("a.md")); err != nil {
		t.Fatalf("%+v", err)
	}
	if result := f.sync(f.alice, workspace.ID, false); result.Suspended() || len(result.Changes) != 1 {
		t.Fatalf("a file removed by hand: %+v", result)
	}

	if err := f.faulty.DeletePrefix(t.Context(), workspace.StoragePrefix()); err != nil {
		t.Fatalf("%+v", err)
	}
	result := f.sync(f.alice, workspace.ID, false)
	if !result.Suspended() || result.Removals != 1 || result.Files != 1 || len(result.Changes) != 0 {
		t.Fatalf("expected a suspended synchronisation, got %+v", result)
	}
	if files := f.files(f.alice, workspace.ID); len(files) != 1 {
		t.Errorf("files were removed before the confirmation: %+v", files)
	}

	if result := f.syncOnly(f.alice, workspace.ID, true); result.Suspended() || len(result.Changes) != 1 {
		t.Errorf("the confirmation did not go through: %+v", result)
	}
}

// D-05.
func TestD05_MassRemoval(t *testing.T) {
	f := newWorkspaces(t)
	f.readable()

	// The fixture allows 5 files: 5 published, 3 removed by hand is under
	// the count, 5 is over it and over the half.
	workspace := f.createIn(f.alice, "Notes", "")

	var upserts []model.Upsert
	for _, name := range []string{"1", "2", "3", "4", "5"} {
		upserts = append(upserts, f.upload(f.alice, workspace.ID, name+".md", name, model.OriginHuman))
	}
	f.publish(f.alice, workspace.ID, upserts)

	for _, name := range []string{"1", "2", "3", "4", "5"} {
		if err := f.faulty.Delete(context.Background(), workspace.FileKey(name+".md")); err != nil {
			t.Fatalf("%+v", err)
		}
	}

	result := f.sync(f.alice, workspace.ID, false)
	if !result.Suspended() || result.Removals != 5 || result.Files != 5 || len(result.Changes) != 0 {
		t.Fatalf("expected a suspended synchronisation, got %+v", result)
	}

	if files := f.files(f.alice, workspace.ID); len(files) != 5 {
		t.Errorf("files were removed before the confirmation: %+v", files)
	}

	// Still suspended until confirmed.
	if again := f.sync(f.alice, workspace.ID, false); !again.Suspended() {
		t.Errorf("the suspension did not hold: %+v", again)
	}

	result = f.sync(f.alice, workspace.ID, true)
	if result.Suspended() || len(result.Changes) != 5 {
		t.Fatalf("unexpected confirmed result %+v", result)
	}

	if files := f.files(f.alice, workspace.ID); len(files) != 0 {
		t.Errorf("the confirmed removals did not apply: %+v", files)
	}
}

// A change handed to a browser that never published it is handed again,
// and nothing writes over it meanwhile.
func TestSync_HandedNotPublished(t *testing.T) {
	f := newWorkspaces(t)
	f.readable()

	workspace := f.createIn(f.alice, "Notes", "")
	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, "a.md", "a1", model.OriginHuman)})

	f.handWrite(workspace, "a.md", "a2")

	first := f.syncOnly(f.alice, workspace.ID, false)
	if len(first.Changes) != 1 {
		t.Fatalf("unexpected result %+v", first)
	}

	// The browser reads the content before it publishes it.
	reader, size, err := f.service.OpenBlob(context.Background(), f.alice, workspace.ID, digest("a2"))
	if err != nil || size != 2 {
		t.Fatalf("the handed content cannot be read: %d, %v", size, err)
	}
	_ = reader.Close()

	// The tab went away. Another publication must not write a1 back.
	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, "c.md", "c", model.OriginHuman)})

	if got, _ := f.inFolder(workspace, "a.md"); got != "a2" {
		t.Fatalf("the change of the folder was written over: %q", got)
	}

	again := f.sync(f.alice, workspace.ID, false)
	if len(again.Changes) != 1 || again.Changes[0].SHA256 != digest("a2") {
		t.Fatalf("the change was not handed again: %+v", again.Changes)
	}

	if files := f.files(f.alice, workspace.ID); files["a.md"].SHA256 != digest("a2") {
		t.Errorf("unexpected files %+v", files)
	}
}

// A workspace whose location does not synchronise answers so.
func TestSync_Disabled(t *testing.T) {
	f := newWorkspaces(t)
	workspace := f.createIn(f.alice, "Notes", "")

	if result := f.syncOnly(f.alice, workspace.ID, false); result.Enabled {
		t.Fatalf("unexpected result %+v", result)
	}

	// Somebody else gets nothing.
	if _, err := f.service.SyncFolder(context.Background(), f.bob, workspace.ID, "tab", 0, false); err == nil {
		t.Errorf("another user synchronised the workspace")
	}
}

// Only the tab that holds the write lease synchronises: it publishes what
// comes back.
func TestSync_NeedsTheLease(t *testing.T) {
	f := newWorkspaces(t)
	f.readable()
	workspace := f.createIn(f.alice, "Notes", "")

	old := f.lease(f.alice, workspace.ID, "tab", false)
	f.lease(f.alice, workspace.ID, "autre", true)

	_, err := f.service.SyncFolder(context.Background(), f.alice, workspace.ID, "tab", old.Epoch, false)
	if commitCode(err) != service.CommitLeaseLost {
		t.Fatalf("expected a lost lease, got %v", err)
	}

	// A tab that only reads gets the current epoch, not the lease.
	reader := f.lease(f.alice, workspace.ID, "lecteur", false)
	if reader.Writer {
		t.Fatalf("the reader took the lease")
	}

	_, err = f.service.SyncFolder(context.Background(), f.alice, workspace.ID, "lecteur", reader.Epoch, false)
	if commitCode(err) != service.CommitLeaseLost {
		t.Fatalf("expected a lost lease for a reader, got %v", err)
	}
	// The writer stopped renewing its lease: it no longer synchronises.
	writer := f.lease(f.alice, workspace.ID, "autre", false)
	f.service.Now = func() time.Time { return time.Now().Add(service.DefaultLeaseTTL + time.Minute) }
	defer func() { f.service.Now = nil }()

	_, err = f.service.SyncFolder(context.Background(), f.alice, workspace.ID, "autre", writer.Epoch, false)
	if commitCode(err) != service.CommitLeaseLost {
		t.Fatalf("expected a lost lease once expired, got %v", err)
	}
}

// A file of the folder where the workspace has a directory, or under one of
// its files, stays out and is named.
func TestSync_KindClash(t *testing.T) {
	f := newWorkspaces(t)
	f.readable()

	workspace := f.createIn(f.alice, "Notes", "")
	f.publish(f.alice, workspace.ID, []model.Upsert{
		f.upload(f.alice, workspace.ID, "doc/a.md", "a", model.OriginHuman),
		{Path: "vide", Dir: true, Origin: model.OriginHuman},
	})

	// An empty directory of the workspace is not written to the folder.
	f.handWrite(workspace, "vide", "un fichier")

	result := f.syncOnly(f.alice, workspace.ID, false)

	if len(result.Changes) != 0 || len(result.Skipped) != 1 || result.Skipped[0].Reason != "kind" {
		t.Fatalf("unexpected result %+v", result)
	}
}

// The copy of a conflict never takes the name of a file already in the
// folder.
func TestSync_ConflictCopyAvoidsFolderFiles(t *testing.T) {
	f := newWorkspaces(t)
	f.readable()

	workspace := f.createIn(f.alice, "Notes", "")
	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, "a.md", "base", model.OriginHuman)})

	f.handWrite(workspace, "a (Partagé).md", "à moi")
	f.handWrite(workspace, "a.md", "dossier")
	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, "a.md", "lightness", model.OriginHuman)})

	result := f.sync(f.alice, workspace.ID, false)

	paths := map[string]string{}
	for _, change := range result.Changes {
		paths[change.Path] = change.ConflictOf
	}

	if len(result.Changes) != 2 || paths["a (Partagé 2).md"] != "a.md" {
		t.Fatalf("unexpected changes %+v", result.Changes)
	}

	if got, _ := f.inFolder(workspace, "a (Partagé).md"); got != "à moi" {
		t.Errorf("the file of the folder was written over: %q", got)
	}
	if got, _ := f.inFolder(workspace, "a (Partagé 2).md"); got != "dossier" {
		t.Errorf("the copy is not in the folder: %q", got)
	}
}

// A change handed before, that lightness changed since, comes back as a
// copy and does not replace the newer version.
func TestSync_HandedThenChangedInLightness(t *testing.T) {
	f := newWorkspaces(t)
	f.readable()

	workspace := f.createIn(f.alice, "Notes", "")
	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, "a.md", "base", model.OriginHuman)})

	f.handWrite(workspace, "a.md", "dossier")

	// Handed, never applied: the tab went away.
	f.syncOnly(f.alice, workspace.ID, false)

	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, "a.md", "plus récent", model.OriginHuman)})

	result := f.sync(f.alice, workspace.ID, false)
	if len(result.Changes) != 1 || result.Changes[0].Path != "a (Partagé).md" || result.Changes[0].ConflictOf != "a.md" {
		t.Fatalf("unexpected changes %+v", result.Changes)
	}

	files := f.files(f.alice, workspace.ID)
	if files["a.md"].SHA256 != digest("plus récent") || files["a (Partagé).md"].SHA256 != digest("dossier") {
		t.Errorf("unexpected files %+v", files)
	}

	if result := f.sync(f.alice, workspace.ID, false); len(result.Changes) != 0 {
		t.Errorf("the conflict came back: %+v", result.Changes)
	}
}

// A location whose readable files are turned on afterwards gets the files
// of its workspaces at the next synchronisation.
func TestSync_ReadableFilesTurnedOn(t *testing.T) {
	f := newWorkspaces(t)

	workspace := f.createIn(f.alice, "Notes", "")
	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, "a.md", "a", model.OriginHuman)})

	if _, ok := f.inFolder(workspace, "a.md"); ok {
		t.Fatalf("a file was written without readable files")
	}

	f.readable()
	f.sync(f.alice, workspace.ID, false)
	f.service.WaitFolders()

	if got, ok := f.inFolder(workspace, "a.md"); !ok || got != "a" {
		t.Errorf("the file did not reach the folder: %q, %v", got, ok)
	}
}

// A file of the folder that cannot be read does not hold back the others.
func TestSync_UnreadableFile(t *testing.T) {
	f := newWorkspaces(t)
	f.readable()

	workspace := f.createIn(f.alice, "Notes", "")
	f.handWrite(workspace, "a.md", "a")
	f.handWrite(workspace, "b.md", "b")

	f.faulty.SetFail(func(op, key string) bool { return op == "read" && key == workspace.FileKey("a.md") })

	result := f.sync(f.alice, workspace.ID, false)
	f.faulty.SetFail(nil)

	if len(result.Changes) != 1 || result.Changes[0].Path != "b.md" || len(result.Skipped) != 1 || result.Skipped[0].Reason != "unreadable" {
		t.Fatalf("unexpected result %+v", result)
	}

	// Next time, it comes back.
	if again := f.sync(f.alice, workspace.ID, false); len(again.Changes) != 1 || again.Changes[0].Path != "a.md" {
		t.Errorf("the file did not come back: %+v", again)
	}
}

// A copy of a conflict removed in lightness goes from the folder too, and
// does not come back.
func TestSync_ConflictCopyRemoved(t *testing.T) {
	f := newWorkspaces(t)
	f.readable()

	workspace := f.createIn(f.alice, "Notes", "")
	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, "a.md", "base", model.OriginHuman)})

	f.handWrite(workspace, "a.md", "dossier")
	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, "a.md", "lightness", model.OriginHuman)})
	f.sync(f.alice, workspace.ID, false)

	if got, _ := f.inFolder(workspace, "a (Partagé).md"); got != "dossier" {
		t.Fatalf("the copy is not in the folder: %q", got)
	}

	f.publish(f.alice, workspace.ID, nil, "a (Partagé).md")

	if _, ok := f.inFolder(workspace, "a (Partagé).md"); ok {
		t.Errorf("the copy stayed in the folder")
	}

	if result := f.sync(f.alice, workspace.ID, false); len(result.Changes) != 0 {
		t.Errorf("the copy came back: %+v", result.Changes)
	}
}

// A write that fails leaves the file of the folder as it was.
func TestPush_FailedWriteKeepsTheFolderFile(t *testing.T) {
	f := newWorkspaces(t)
	f.readable()

	workspace := f.createIn(f.alice, "Notes", "")
	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, "a.md", "v1", model.OriginHuman)})

	f.faulty.SetFail(func(op, key string) bool { return op == "commit" && key == workspace.FileKey("a.md") })
	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, "a.md", "v2", model.OriginHuman)})
	f.faulty.SetFail(nil)

	if got, ok := f.inFolder(workspace, "a.md"); !ok || got != "v1" {
		t.Errorf("the file of the folder was touched: %q, %v", got, ok)
	}
}

// A directory of the folder where the workspace now has a file is left
// alone: nothing of the folder is removed to make room, and the other
// files go through.
func TestPush_DirectoryReplacedByAFile(t *testing.T) {
	f := newWorkspaces(t)
	f.readable()

	workspace := f.createIn(f.alice, "Notes", "")
	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, "doc/a.md", "a", model.OriginHuman)})

	// A file of the folder the workspace does not know, in that directory.
	f.handWrite(workspace, "doc/à moi.md", "à moi")

	f.publish(f.alice, workspace.ID, []model.Upsert{
		f.upload(f.alice, workspace.ID, "doc", "un fichier", model.OriginHuman),
		f.upload(f.alice, workspace.ID, "b.md", "b", model.OriginHuman),
	}, "doc")

	if got, ok := f.inFolder(workspace, "doc/à moi.md"); !ok || got != "à moi" {
		t.Errorf("a file of the folder was removed: %q, %v", got, ok)
	}
	if _, ok := f.inFolder(workspace, "doc/a.md"); ok {
		t.Errorf("the file the workspace removed stayed")
	}
	if got, _ := f.inFolder(workspace, "b.md"); got != "b" {
		t.Errorf("the other file did not go through: %q", got)
	}
}

// A path too long for a key of the location, once in the folder, is
// refused at the commit.
func TestCommit_PathTooLongForTheFolder(t *testing.T) {
	f := newWorkspaces(t)
	workspace := f.createIn(f.alice, "Notes", strings.Repeat("a", 40)+"/"+strings.Repeat("b", 40))

	// 986 bytes: a path the workspace takes, but not once in the folder.
	long := strings.Repeat("c", 245) + "/" + strings.Repeat("d", 245) + "/" + strings.Repeat("e", 245) + "/" + strings.Repeat("f", 245) + ".md"
	lease := f.lease(f.alice, workspace.ID, "tab", false)
	upsert := f.upload(f.alice, workspace.ID, long, "x", model.OriginHuman)

	_, err := f.service.Commit(context.Background(), f.alice, workspace.ID, model.Batch{OperationID: "op", BaseRevision: 1, LeaseEpoch: lease.Epoch, Upserts: []model.Upsert{upsert}})
	if commitCode(err) != service.CommitInvalidPath {
		t.Fatalf("expected an invalid path, got %v", err)
	}
}

// A content handed before whose tag moved, without a change, is handed
// again where it was going: no copy.
func TestSync_HandedContentUnderANewTag(t *testing.T) {
	f := newWorkspaces(t)
	f.readable()

	workspace := f.createIn(f.alice, "Notes", "")
	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, "a.md", "base", model.OriginHuman)})

	f.handWrite(workspace, "a.md", "dossier")
	f.syncOnly(f.alice, workspace.ID, false)

	// Written again, the same bytes: another tag.
	f.handWrite(workspace, "a.md", "dossier")

	result := f.sync(f.alice, workspace.ID, false)
	if len(result.Changes) != 1 || result.Changes[0].Path != "a.md" || result.Changes[0].ConflictOf != "" {
		t.Fatalf("unexpected changes %+v", result.Changes)
	}

	if files := f.files(f.alice, workspace.ID); files["a.md"].SHA256 != digest("dossier") || len(files) != 1 {
		t.Errorf("unexpected files %+v", files)
	}
}

// A change handed before, written again in the folder with the same bytes
// while lightness published a newer version: it lands apart, as when the
// tag did not move.
func TestSync_HandedUnderANewTagThenChangedInLightness(t *testing.T) {
	f := newWorkspaces(t)
	f.readable()

	workspace := f.createIn(f.alice, "Notes", "")
	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, "a.md", "base", model.OriginHuman)})

	f.handWrite(workspace, "a.md", "dossier")
	f.syncOnly(f.alice, workspace.ID, false)

	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, "a.md", "plus récent", model.OriginHuman)})
	f.handWrite(workspace, "a.md", "dossier")

	result := f.sync(f.alice, workspace.ID, false)
	if len(result.Changes) != 1 || result.Changes[0].Path != "a (Partagé).md" || result.Changes[0].ConflictOf != "a.md" {
		t.Fatalf("unexpected changes %+v", result.Changes)
	}

	files := f.files(f.alice, workspace.ID)
	if files["a.md"].SHA256 != digest("plus récent") || files["a (Partagé).md"].SHA256 != digest("dossier") {
		t.Errorf("unexpected files %+v", files)
	}
}

// A file changed in the folder while lightness prepares its write is not
// written over: it is left to the synchronisation, which brings it back.
func TestPush_ChangedDuringTheWrite(t *testing.T) {
	f := newWorkspaces(t)
	f.readable()

	workspace := f.createIn(f.alice, "Notes", "")
	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, "a.md", "v1", model.OriginHuman)})

	ctx := context.Background()
	done := false

	// While the content of lightness goes to the location, someone writes
	// the file in the folder: through the connector underneath, the hook
	// runs under the lock of the faulty one.
	f.faulty.SetFail(func(op, key string) bool {
		if op != "write" || done || !strings.Contains(key, "/file-") {
			return false
		}
		done = true

		time.Sleep(20 * time.Millisecond)
		staging := workspace.StagingKey("hand")
		if err := f.faulty.Connector.WriteProvisional(ctx, staging, strings.NewReader("dossier")); err != nil {
			t.Errorf("%+v", err)
		}
		if err := f.faulty.Connector.Commit(ctx, staging, workspace.FileKey("a.md")); err != nil {
			t.Errorf("%+v", err)
		}

		return false
	})

	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, "a.md", "v2", model.OriginHuman)})
	f.faulty.SetFail(nil)

	if !done {
		t.Fatalf("the write never happened")
	}
	if got, _ := f.inFolder(workspace, "a.md"); got != "dossier" {
		t.Fatalf("the change of the folder was written over: %q", got)
	}

	result := f.sync(f.alice, workspace.ID, false)
	if len(result.Changes) != 1 || result.Changes[0].ConflictOf != "a.md" {
		t.Errorf("unexpected changes %+v", result.Changes)
	}
}

// bucket adds to a connector an object a directory of the disk could not
// be: a file p next to files under p/, as S3 allows.
type bucket struct {
	port.Connector

	key, content string
}

func (b bucket) Scan(ctx context.Context, prefix string) ([]port.ObjectInfo, error) {
	objects, err := b.Connector.Scan(ctx, prefix)
	if err != nil || !strings.HasPrefix(b.key, prefix) {
		return objects, err
	}

	return append(objects, port.ObjectInfo{Key: b.key, Size: int64(len(b.content)), Tag: "seau"}), nil
}

func (b bucket) Read(ctx context.Context, key string) (io.ReadCloser, error) {
	if key == b.key {
		return io.NopCloser(strings.NewReader(b.content)), nil
	}

	return b.Connector.Read(ctx, key)
}

// A file of the folder next to files under it, as in a bucket: both stay
// out, named, and the rest comes through.
func TestSync_FileAndDirectoryInTheFolder(t *testing.T) {
	f := newWorkspaces(t)
	f.readable()

	workspace := f.createIn(f.alice, "Notes", "")
	f.handWrite(workspace, "doc/a.md", "a")
	f.handWrite(workspace, "b.md", "b")

	f.faulty.Connector = bucket{Connector: f.faulty.Connector, key: workspace.FileKey("doc"), content: "un fichier"}

	result := f.syncOnly(f.alice, workspace.ID, false)

	if len(result.Changes) != 1 || result.Changes[0].Path != "b.md" {
		t.Errorf("unexpected changes %+v", result.Changes)
	}

	kinds := map[string]bool{}
	for _, skipped := range result.Skipped {
		if skipped.Reason == "kind" {
			kinds[skipped.Path] = true
		}
	}
	if !kinds["doc"] || !kinds["doc/a.md"] {
		t.Errorf("unexpected skipped %+v", result.Skipped)
	}
}

// A change handed again whose copy path now holds something newer in the
// workspace lands on another copy: the newer one stays.
func TestSync_HandedCopyPathTakenSince(t *testing.T) {
	f := newWorkspaces(t)
	f.readable()

	workspace := f.createIn(f.alice, "Notes", "")
	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, "a.md", "base", model.OriginHuman)})

	// Changed on both sides: handed to a copy, never applied.
	f.handWrite(workspace, "a.md", "dossier")
	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, "a.md", "lightness", model.OriginHuman)})
	first := f.syncOnly(f.alice, workspace.ID, false)
	if len(first.Changes) != 1 || first.Changes[0].ConflictOf != "a.md" {
		t.Fatalf("unexpected changes %+v", first.Changes)
	}
	copyPath := first.Changes[0].Path

	// Someone writes that very path in lightness meanwhile.
	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, copyPath, "à moi", model.OriginHuman)})

	result := f.sync(f.alice, workspace.ID, false)
	if len(result.Changes) != 1 || result.Changes[0].Path == copyPath || result.Changes[0].ConflictOf != "a.md" {
		t.Fatalf("unexpected changes %+v", result.Changes)
	}

	files := f.files(f.alice, workspace.ID)
	if files[copyPath].SHA256 != digest("à moi") || files[result.Changes[0].Path].SHA256 != digest("dossier") {
		t.Errorf("unexpected files %+v", files)
	}
}

// A conflict resolved by taking the version of the folder at the path
// itself, the copy never published: it is settled, not handed again.
func TestSync_ConflictResolvedAtThePath(t *testing.T) {
	f := newWorkspaces(t)
	f.readable()

	workspace := f.createIn(f.alice, "Notes", "")
	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, "a.md", "base", model.OriginHuman)})

	f.handWrite(workspace, "a.md", "dossier")
	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, "a.md", "lightness", model.OriginHuman)})

	if first := f.syncOnly(f.alice, workspace.ID, false); len(first.Changes) != 1 || first.Changes[0].ConflictOf != "a.md" {
		t.Fatalf("unexpected changes %+v", first.Changes)
	}

	// The person keeps the version of the folder, at a.md.
	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, "a.md", "dossier", model.OriginHuman)})

	if result := f.syncOnly(f.alice, workspace.ID, false); len(result.Changes) != 0 {
		t.Errorf("the conflict came back: %+v", result.Changes)
	}
	if got, _ := f.inFolder(workspace, "a.md"); got != "dossier" {
		t.Errorf("unexpected folder content %q", got)
	}
}

// A copy path a file of the folder took since the conflict was handed:
// the copy goes elsewhere, and both come through. Without an extension,
// the path comes before its copy in the order of the folder.
func TestSync_HandedCopyPathTakenInTheFolder(t *testing.T) {
	f := newWorkspaces(t)
	f.readable()

	workspace := f.createIn(f.alice, "Notes", "")
	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, "notes", "base", model.OriginHuman)})

	f.handWrite(workspace, "notes", "dossier")
	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, "notes", "lightness", model.OriginHuman)})

	first := f.syncOnly(f.alice, workspace.ID, false)
	if len(first.Changes) != 1 {
		t.Fatalf("unexpected changes %+v", first.Changes)
	}
	copyPath := first.Changes[0].Path

	f.handWrite(workspace, copyPath, "autre")

	result := f.sync(f.alice, workspace.ID, false)

	seen := map[string]bool{}
	for _, change := range result.Changes {
		if seen[change.Path] {
			t.Fatalf("two changes on %q: %+v", change.Path, result.Changes)
		}
		seen[change.Path] = true
	}

	files := f.files(f.alice, workspace.ID)
	if files[copyPath].SHA256 != digest("autre") {
		t.Errorf("the file of the folder was lost: %+v", files)
	}

	found := false
	for p, file := range files {
		if p != copyPath && p != "notes" && file.SHA256 == digest("dossier") {
			found = true
		}
	}
	if !found {
		t.Errorf("the handed copy was lost: %+v", files)
	}
}

// The folder of a deleted workspace is released once its files are gone,
// and not before: a cleanup that fails keeps it.
func TestDelete_ReleasesTheFolderAfterItsCleanup(t *testing.T) {
	f := newWorkspaces(t)
	f.readable()
	ctx := context.Background()

	failed := f.createIn(f.alice, "Échec", "")
	f.faulty.SetFail(func(op, _ string) bool { return op == "delete" || op == "delete_prefix" })
	_ = f.service.Delete(ctx, f.alice, failed.ID, failed.Name)
	f.faulty.SetFail(nil)

	if stored, err := f.store.GetWorkspace(ctx, failed.ID); err != nil || stored.Folder == nil || stored.Status != model.WorkspaceCleanupFailed {
		t.Errorf("a failed cleanup released the folder: %+v, %v", stored, err)
	}

	done := f.createIn(f.alice, "Fini", "")
	if err := f.service.Delete(ctx, f.alice, done.ID, done.Name); err != nil {
		t.Fatalf("%+v", err)
	}

	if stored, err := f.store.GetWorkspace(ctx, done.ID); err != nil || stored.Folder != nil {
		t.Errorf("the folder was kept after its cleanup: %+v, %v", stored, err)
	}
}

// A file of the workspace where the folder, a bucket, holds files under
// that path: nothing is written next to them.
func TestPush_FileWhereTheFolderHoldsFilesUnder(t *testing.T) {
	f := newWorkspaces(t)
	f.readable()

	workspace := f.createIn(f.alice, "Notes", "")
	f.faulty.Connector = bucket{Connector: f.faulty.Connector, key: workspace.FileKey("doc/a.md"), content: "a"}

	f.publish(f.alice, workspace.ID, []model.Upsert{
		f.upload(f.alice, workspace.ID, "doc", "un fichier", model.OriginHuman),
		f.upload(f.alice, workspace.ID, "b.md", "b", model.OriginHuman),
	})

	if _, ok := f.inFolder(workspace, "doc"); ok {
		t.Errorf("the file was written next to the files under it")
	}
	if got, _ := f.inFolder(workspace, "b.md"); got != "b" {
		t.Errorf("the other file did not go through: %q", got)
	}
}

// A file of the folder replaced by a directory of the same name, and the
// reverse: one synchronisation brings the replacement, removal first.
func TestSync_ReplacementInOnePass(t *testing.T) {
	f := newWorkspaces(t)
	f.readable()
	ctx := context.Background()

	workspace := f.createIn(f.alice, "Notes", "")
	f.publish(f.alice, workspace.ID, []model.Upsert{
		f.upload(f.alice, workspace.ID, "doc", "un fichier", model.OriginHuman),
		f.upload(f.alice, workspace.ID, "rep/a.md", "a", model.OriginHuman),
	})

	// doc becomes a directory, rep a file.
	if err := f.faulty.Delete(ctx, workspace.FileKey("doc")); err != nil {
		t.Fatalf("%+v", err)
	}
	f.handWrite(workspace, "doc/b.md", "b")
	if err := f.faulty.DeletePrefix(ctx, workspace.FileKey("rep")+"/"); err != nil {
		t.Fatalf("%+v", err)
	}
	f.handWrite(workspace, "rep", "un autre fichier")

	result := f.sync(f.alice, workspace.ID, false)
	if len(result.Skipped) != 0 {
		t.Errorf("unexpected skipped %+v", result.Skipped)
	}

	var order []string
	for _, change := range result.Changes {
		order = append(order, change.Path)
	}
	if strings.Join(order, ",") != "doc,rep/a.md,doc/b.md,rep" {
		t.Errorf("unexpected order %q", order)
	}

	files := f.files(f.alice, workspace.ID)
	if files["doc/b.md"].SHA256 != digest("b") || files["rep"].SHA256 != digest("un autre fichier") {
		t.Errorf("unexpected files %+v", files)
	}
	if _, ok := files["doc"]; ok && !files["doc"].Dir {
		t.Errorf("the old file doc stayed: %+v", files)
	}
}

// The workspace replaces a file with a directory of the same name: one
// write brings it to the folder.
func TestPush_FileReplacedByADirectory(t *testing.T) {
	f := newWorkspaces(t)
	f.readable()

	workspace := f.createIn(f.alice, "Notes", "")
	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, "doc", "un fichier", model.OriginHuman)})

	f.publish(f.alice, workspace.ID, []model.Upsert{f.upload(f.alice, workspace.ID, "doc/a.md", "a", model.OriginHuman)}, "doc")

	if got, ok := f.inFolder(workspace, "doc/a.md"); !ok || got != "a" {
		t.Errorf("the file under the new directory did not come: %q, %v", got, ok)
	}
}

// The workspace holds both Unicode forms of one name: the twin the folder
// cannot tell apart is named, never removed from the workspace.
func TestSync_UnicodeTwinsAreNotRemoved(t *testing.T) {
	f := newWorkspaces(t)
	f.readable()

	workspace := f.createIn(f.alice, "Notes", "")
	f.publish(f.alice, workspace.ID, []model.Upsert{
		f.upload(f.alice, workspace.ID, "café.md", "composé", model.OriginHuman),
		f.upload(f.alice, workspace.ID, "café.md", "décomposé", model.OriginHuman),
	})

	result := f.sync(f.alice, workspace.ID, false)
	for _, change := range result.Changes {
		if change.Removed {
			t.Errorf("a twin was removed: %+v", result.Changes)
		}
	}

	if files := f.files(f.alice, workspace.ID); len(files) != 2 {
		t.Errorf("unexpected files %+v", files)
	}
}

// Nested directories emptied by removals of the folder give way to a file
// of the same name as the outermost, in one synchronisation.
func TestSync_NestedDirectoriesReplacedByAFile(t *testing.T) {
	f := newWorkspaces(t)
	f.readable()
	ctx := context.Background()

	workspace := f.createIn(f.alice, "Notes", "")
	f.publish(f.alice, workspace.ID, []model.Upsert{
		{Path: "a", Dir: true, Origin: model.OriginHuman},
		{Path: "a/b", Dir: true, Origin: model.OriginHuman},
		f.upload(f.alice, workspace.ID, "a/b/c.md", "c", model.OriginHuman),
	})

	if err := f.faulty.DeletePrefix(ctx, workspace.FileKey("a")+"/"); err != nil {
		t.Fatalf("%+v", err)
	}
	f.handWrite(workspace, "a", "à plat")

	result := f.syncOnly(f.alice, workspace.ID, false)
	if len(result.Skipped) != 0 {
		t.Errorf("unexpected skipped %+v", result.Skipped)
	}

	var paths []string
	for _, change := range result.Changes {
		paths = append(paths, change.Path)
	}
	if strings.Join(paths, ",") != "a/b/c.md,a" {
		t.Errorf("unexpected changes %q", paths)
	}
}
