package backup_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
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
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/internal/testkit"
)

// The archive carries the sealed secrets of a personal location as the
// database holds them, never in clear. A restore with the same key writes
// the objects back to the remote service; with another key, or none, it
// cannot open the location and loads nothing.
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

	var archive bytes.Buffer
	if err := backup.Export(ctx, src, same, &archive); err != nil {
		t.Fatalf("export: %+v", err)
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

	// The objects go back to the remote service on restore: remove them.
	if err := os.RemoveAll(filepath.Join(dav.Dir, "lightness", "ws")); err != nil {
		t.Fatalf("%+v", err)
	}

	for name, keyRef := range map[string]string{"another key": "env:BACKUP_OTHER_KEY", "no key": ""} {
		dst := open()

		err := backup.Restore(ctx, dst, factory(keyRef), bytes.NewReader(archive.Bytes()), backup.RestoreOptions{})
		if err == nil {
			t.Fatalf("%s: the restore succeeded without the key of the archive", name)
		}

		if strings.Contains(err.Error(), password) {
			t.Fatalf("%s: the error holds the password", name)
		}

		if _, err := dst.GetStorage(ctx, location.ID); !errors.Is(err, port.ErrNotFound) {
			t.Fatalf("%s: the failed restore left rows: %v", name, err)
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

	// A workspace of somebody else that points at the location, which only
	// an altered database holds, is reported, not read.
	intruder := &model.Workspace{ID: "intrus", OwnerID: "bob", Name: "Intrus", StorageID: location.ID, Status: model.WorkspaceActive, Revision: 2}
	if err := dst.CreateWorkspace(ctx, intruder); err != nil {
		t.Fatalf("%+v", err)
	}

	report, err = backup.Verify(ctx, dst, same, backup.VerifyOptions{})
	if err != nil || len(report.Problems) != 1 || report.Problems[0].WorkspaceID != "intrus" || !strings.Contains(report.Problems[0].Error, "another user") {
		t.Fatalf("verify: %+v, %v", report, err)
	}
}
