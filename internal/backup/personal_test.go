package backup_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gormstore "github.com/bornholm/lightness/internal/adapter/gorm"
	"github.com/bornholm/lightness/internal/adapter/secret"
	"github.com/bornholm/lightness/internal/adapter/storage"
	"github.com/bornholm/lightness/internal/adapter/storage/webdav"
	"github.com/bornholm/lightness/internal/backup"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/policy"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/internal/testkit"
)

// The archive carries the row of a personal location, with its secrets
// sealed as the database holds them, and none of its files: they stay on
// the service of the user. Neither the backup nor the restore opens the
// location, so neither needs its key or its service.
func TestPersonalLocation(t *testing.T) {
	ctx := context.Background()
	const password = "secret-du-webdav-perso"

	t.Setenv("BACKUP_TEST_KEY", strings.Repeat("ab", 32))
	t.Setenv("BACKUP_OTHER_KEY", strings.Repeat("cd", 32))

	dav := testkit.NewWebDAV(t, "alice", password)

	factory := func(keyRef string) *storage.Factory {
		f := storage.NewFactory(secret.Resolver{}, webdav.Definition())
		f.Sealer = &secret.Sealer{Secrets: secret.Resolver{}, KeyRef: keyRef}
		f.Network = testkit.LoopbackGuard(dav.TLS())

		return f
	}
	same := factory("env:BACKUP_TEST_KEY")

	open := func() *gormstore.Store {
		store, err := gormstore.Open(filepath.Join(t.TempDir(), "lightness.sqlite"))
		if err != nil {
			t.Fatalf("%+v", err)
		}
		t.Cleanup(func() { _ = store.Close() })

		return store
	}

	src := open()

	user, err := src.UpsertUser(ctx, model.Identity{Issuer: "test", Subject: "alice", Email: "alice@exemple.fr"}, time.Now())
	if err != nil {
		t.Fatalf("%+v", err)
	}

	alice := &service.Principal{User: user, Role: "analyst", Policies: policy.Set{Role: &model.Policy{
		Scope: model.ScopeRole, Role: "analyst", Version: 1,
		Document: model.PolicyDocument{Storages: model.ListRule{Allow: []string{model.PersonalStorages}}},
	}}}

	storages := &service.PersonalStorages{Store: src, Connectors: same, Sealer: same.Sealer, Kinds: []service.StorageKind{{
		Name: webdav.Kind, Fields: []service.StorageField{{Key: "url", Required: true}, {Key: "username"}, {Key: "password", Secret: true}},
	}}}

	location, err := storages.Save(ctx, alice, service.PersonalStorageInput{
		Kind: webdav.Kind, Name: "Mon WebDAV", Enabled: true,
		Values: map[string]string{"url": dav.URL, "username": "alice"}, Secrets: map[string]string{"password": password},
	})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	workspaces := &service.Workspaces{Store: src, Connectors: same}
	t.Cleanup(workspaces.WaitFolders)

	created, err := workspaces.Create(ctx, alice, service.CreateRequest{Name: "Perso", StorageID: location.ID})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	content := "contenu personnel"
	if err := workspaces.PutBlob(ctx, alice, created.Workspace.ID, digest(content), strings.NewReader(content)); err != nil {
		t.Fatalf("%+v", err)
	}

	if _, err := workspaces.Commit(ctx, alice, created.Workspace.ID, model.Batch{
		OperationID: "op1", BaseRevision: 1,
		Upserts: []model.Upsert{{Path: "notes.md", SHA256: digest(content), Size: int64(len(content)), Origin: model.OriginHuman}},
	}); err != nil {
		t.Fatalf("%+v", err)
	}

	// The backup never opens the location: it works without the key that
	// would unseal its secrets.
	var archive bytes.Buffer

	skipped, err := backup.Export(ctx, src, factory(""), &archive)
	if err != nil {
		t.Fatalf("export: %+v", err)
	}

	if len(skipped) != 1 || skipped[0].WorkspaceID != created.Workspace.ID || skipped[0].StorageID != location.ID {
		t.Fatalf("skipped: %+v", skipped)
	}

	gz, err := gzip.NewReader(bytes.NewReader(archive.Bytes()))
	if err != nil {
		t.Fatalf("%+v", err)
	}

	plain, err := io.ReadAll(gz)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if bytes.Contains(plain, []byte(password)) || !bytes.Contains(plain, []byte(`"SealedSecrets":{"password":`)) {
		t.Fatalf("the archive does not hold the sealed password only")
	}

	if bytes.Contains(plain, []byte(content)) {
		t.Fatalf("the archive holds a file of the personal location")
	}

	// The restore loads the rows whatever the key, and without the service:
	// with another key the user enters the secrets again.
	for name, keyRef := range map[string]string{"another key": "env:BACKUP_OTHER_KEY", "no key": ""} {
		dst := open()

		if err := backup.Restore(ctx, dst, factory(keyRef), bytes.NewReader(archive.Bytes()), backup.RestoreOptions{}); err != nil {
			t.Fatalf("%s: restore: %+v", name, err)
		}

		if _, err := dst.GetWorkspace(ctx, created.Workspace.ID); err != nil {
			t.Fatalf("%s: the workspace was not restored: %v", name, err)
		}
	}

	dst := open()
	if err := backup.Restore(ctx, dst, same, bytes.NewReader(archive.Bytes()), backup.RestoreOptions{}); err != nil {
		t.Fatalf("restore: %+v", err)
	}

	restored, err := dst.GetStorage(ctx, location.ID)
	if err != nil || restored.OwnerID != user.ID || len(restored.SealedSecrets["password"]) == 0 {
		t.Fatalf("restored location: %+v, %v", restored, err)
	}

	report, err := backup.Verify(ctx, dst, same, backup.VerifyOptions{Deep: true})
	if err != nil || !report.OK() {
		t.Fatalf("verify: %+v, %v", report, err)
	}

	// What is wrong on a personal location is reported apart and does not
	// fail the verification: here the location cannot be opened, then one
	// of its files is gone.
	report, err = backup.Verify(ctx, dst, factory(""), backup.VerifyOptions{})
	if err != nil || !report.OK() || report.Clean() {
		t.Fatalf("verify without the key: %+v, %v", report, err)
	}

	if down := report.Personal.Unreachable; len(down) != 1 || down[0].StorageID != location.ID || down[0].OwnerID != user.ID {
		t.Fatalf("personal unreachable: %+v", report.Personal)
	}

	connector, err := same.Open(ctx, restored)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if err := connector.Delete(ctx, created.Workspace.ObjectKey(digest(content))); err != nil {
		t.Fatalf("%+v", err)
	}

	report, err = backup.Verify(ctx, dst, same, backup.VerifyOptions{})
	if err != nil || !report.OK() || len(report.Personal.Problems) != 1 || len(report.Personal.Problems[0].Missing) != 1 {
		t.Fatalf("verify with a missing file: %+v, %v", report, err)
	}

	// A workspace of somebody else that points at the location, which only
	// an altered database holds, is reported, not read.
	intruder := &model.Workspace{ID: "intrus", OwnerID: "bob", Name: "Intrus", StorageID: location.ID, Status: model.WorkspaceActive, Revision: 2}
	if err := dst.CreateWorkspace(ctx, intruder); err != nil {
		t.Fatalf("%+v", err)
	}

	// The fault is one of the database: it counts whether the location
	// opens or not, and so does a revision the database does not hold.
	for name, f := range map[string]*storage.Factory{"open": same, "closed": factory("")} {
		report, err = backup.Verify(ctx, dst, f, backup.VerifyOptions{})
		if err != nil || report.OK() || len(report.Problems) != 1 || report.Problems[0].WorkspaceID != "intrus" || !strings.Contains(report.Problems[0].Error, "another user") {
			t.Fatalf("verify, location %s: %+v, %v", name, report, err)
		}
	}

	lost := &model.Workspace{ID: "perdu", OwnerID: user.ID, Name: "Perdu", StorageID: location.ID, Status: model.WorkspaceActive, Revision: 7}
	if err := dst.CreateWorkspace(ctx, lost); err != nil {
		t.Fatalf("%+v", err)
	}

	report, err = backup.Verify(ctx, dst, same, backup.VerifyOptions{})
	if err != nil || len(report.Problems) != 2 || report.Problems[1].WorkspaceID != "perdu" || report.Problems[1].Error == "" {
		t.Fatalf("verify with a lost revision: %+v, %v", report, err)
	}
}

// The archive carries the read-only locations and the objects of the plugins,
// personal ones included, with what people answered. What a plugin made of
// them is not in it: the next job builds it again.
func TestPluginObjects(t *testing.T) {
	ctx := t.Context()
	open := func() *gormstore.Store {
		store, err := gormstore.Open(filepath.Join(t.TempDir(), "lightness.sqlite"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = store.Close() })

		return store
	}

	src, factory := open(), storage.NewFactory(secret.Resolver{}, webdav.Definition())
	location := &model.ReadLocation{OwnerID: "alice", Name: "Notes", Kind: webdav.Kind, Enabled: true, SealedSecrets: map[string][]byte{"password": []byte("sealed")}}
	if err := src.CreateUserReadLocation(ctx, location, 1); err != nil {
		t.Fatal(err)
	}
	object := &model.PluginObject{PluginID: "library", Type: "collection", OwnerID: "alice", Name: "Mes notes", Values: `{"x":1}`, Enabled: true}
	if err := src.SavePluginObject(ctx, object); err != nil {
		t.Fatal(err)
	}
	if err := src.ReportPluginObject(ctx, &model.PluginObjectState{ObjectID: object.ID, State: "warning", ConfirmKey: "k", ReportedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := src.ConfirmPluginObject(ctx, object.ID, "k"); err != nil {
		t.Fatal(err)
	}

	var archive bytes.Buffer
	if _, err := backup.Export(ctx, src, factory, &archive); err != nil {
		t.Fatal(err)
	}
	dst := open()
	if err := backup.Restore(ctx, dst, factory, &archive, backup.RestoreOptions{}); err != nil {
		t.Fatal(err)
	}

	gotLocation, err := dst.GetReadLocation(ctx, location.ID)
	if err != nil || gotLocation.OwnerID != "alice" || string(gotLocation.SealedSecrets["password"]) != "sealed" {
		t.Errorf("location = %+v, %v", gotLocation, err)
	}
	gotObject, err := dst.GetPluginObject(ctx, object.ID)
	if err != nil || gotObject.OwnerID != "alice" || gotObject.Values != object.Values || !gotObject.Enabled {
		t.Errorf("object = %+v, %v", gotObject, err)
	}
	if states, err := dst.PluginObjectStates(ctx, "library"); err != nil || states[object.ID].Confirmed != "k" {
		t.Errorf("states = %+v, %v", states, err)
	}
}
