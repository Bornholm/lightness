package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gormstore "github.com/bornholm/lightness/internal/adapter/gorm"
	"github.com/bornholm/lightness/internal/adapter/netguard"
	"github.com/bornholm/lightness/internal/adapter/secret"
	"github.com/bornholm/lightness/internal/adapter/storage"
	"github.com/bornholm/lightness/internal/adapter/storage/local"
	"github.com/bornholm/lightness/internal/adapter/storage/s3"
	"github.com/bornholm/lightness/internal/adapter/storage/webdav"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/policy"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/internal/testkit"
)

const davPassword = "mot-de-passe-tres-secret"

type personalFixture struct {
	t          *testing.T
	store      *gormstore.Store
	factory    *storage.Factory
	workspaces *service.Workspaces
	storages   *service.PersonalStorages
	dav        *testkit.WebDAV
	shared     *model.StorageLocation
}

func personalKinds(factory *storage.Factory) []service.StorageKind {
	kinds := []service.StorageKind{}

	for _, kind := range factory.PersonalKinds() {
		fields := []service.StorageField{}
		for _, field := range kind.PersonalFields() {
			fields = append(fields, service.StorageField{Key: field.Key, Label: field.Label, Secret: field.Secret, Required: field.Required})
		}

		kinds = append(kinds, service.StorageKind{Name: kind.Name, Fields: fields})
	}

	return kinds
}

func newPersonal(t *testing.T) *personalFixture {
	t.Helper()

	t.Setenv("PERSONAL_TEST_KEY", strings.Repeat("ab", 32))

	store, err := gormstore.Open(filepath.Join(t.TempDir(), "test.sqlite"))
	if err != nil {
		t.Fatalf("%+v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	dav := testkit.NewWebDAV(t, "alice", davPassword)

	factory := storage.NewFactory(secret.Resolver{}, local.Definition(), s3.Definition(), webdav.Definition())
	factory.Sealer = &secret.Sealer{Secrets: secret.Resolver{}, KeyRef: "env:PERSONAL_TEST_KEY"}
	factory.Network = testkit.LoopbackGuard(dav.TLS())

	shared := &model.StorageLocation{Name: "Partagé", Kind: local.Kind, Config: map[string]string{"root": t.TempDir()}, Enabled: true}
	if err := store.SaveStorage(context.Background(), shared); err != nil {
		t.Fatalf("%+v", err)
	}

	workspaces := &service.Workspaces{Store: store, Connectors: factory}
	t.Cleanup(workspaces.WaitFolders)

	return &personalFixture{
		t: t, store: store, factory: factory, dav: dav, shared: shared,
		workspaces: workspaces,
		storages: &service.PersonalStorages{
			Store: store, Connectors: factory, Sealer: factory.Sealer, Kinds: personalKinds(factory),
		},
	}
}

// principal signs a user in with a role whose storages rule is given, and an
// instance policy.
func (f *personalFixture) principal(name string, role, instance model.ListRule) *service.Principal {
	f.t.Helper()

	user, err := f.store.UpsertUser(context.Background(), model.Identity{Issuer: "test", Subject: name, Email: name + "@exemple.fr"}, time.Now())
	if err != nil {
		f.t.Fatalf("%+v", err)
	}

	return &service.Principal{User: user, Role: "analyst", Policies: policy.Set{
		Instance: &model.Policy{Scope: model.ScopeInstance, Version: 1, Document: model.PolicyDocument{Storages: instance}},
		Role:     &model.Policy{Scope: model.ScopeRole, Role: "analyst", Version: 1, Document: model.PolicyDocument{Storages: role}},
	}}
}

var personalRight = model.ListRule{Allow: []string{model.PersonalStorages}}

func (f *personalFixture) saveDAV(p *service.Principal, name string) *model.StorageLocation {
	f.t.Helper()

	location, err := f.storages.Save(context.Background(), p, service.PersonalStorageInput{
		Kind: webdav.Kind, Name: name, Enabled: true,
		Values:  map[string]string{"url": f.dav.URL, "username": "alice"},
		Secrets: map[string]string{"password": davPassword},
	})
	if err != nil {
		f.t.Fatalf("%+v", err)
	}

	return location
}

func TestPersonalStorages_OwnerUsesTheirLocation(t *testing.T) {
	f := newPersonal(t)
	ctx := context.Background()
	alice := f.principal("alice", personalRight, model.ListRule{})

	location := f.saveDAV(alice, "Mon WebDAV")

	if _, err := f.storages.Diagnose(ctx, alice, location.ID); err != nil {
		t.Fatalf("diagnose: %+v", err)
	}

	created, err := f.workspaces.Create(ctx, alice, service.CreateRequest{Name: "Notes", StorageID: location.ID})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	content := "bonjour"
	if err := f.workspaces.PutBlob(ctx, alice, created.Workspace.ID, digest(content), strings.NewReader(content)); err != nil {
		t.Fatalf("%+v", err)
	}

	if _, err := f.workspaces.Commit(ctx, alice, created.Workspace.ID, model.Batch{
		OperationID: "op-1", BaseRevision: 1,
		Upserts: []model.Upsert{{Path: "notes.md", SHA256: digest(content), Size: int64(len(content)), Origin: model.OriginHuman}},
	}); err != nil {
		t.Fatalf("%+v", err)
	}

	reader, _, err := f.workspaces.OpenBlob(ctx, alice, created.Workspace.ID, digest(content))
	if err != nil {
		t.Fatalf("%+v", err)
	}
	got, _ := io.ReadAll(reader)
	reader.Close()

	if string(got) != content {
		t.Fatalf("read %q", got)
	}

	matches, _ := filepath.Glob(filepath.Join(f.dav.Dir, "lightness", filepath.FromSlash(created.Workspace.FolderName()), model.DataFolder, "objects", "*"))
	if len(matches) != 1 {
		t.Fatalf("want the object on the WebDAV server, found %v", matches)
	}
}

func TestPersonalStorages_SecretsAreSealed(t *testing.T) {
	f := newPersonal(t)
	ctx := context.Background()
	alice := f.principal("alice", personalRight, model.ListRule{})

	location := f.saveDAV(alice, "Mon WebDAV")

	stored, err := f.store.GetStorage(ctx, location.ID)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	row, _ := json.Marshal(stored)
	if strings.Contains(string(row), davPassword) {
		t.Fatalf("the stored row holds the password: %s", row)
	}

	if len(stored.SealedSecrets["password"]) == 0 || stored.Config["password"] != "" || stored.OwnerID != alice.User.ID {
		t.Fatalf("unexpected row: %+v", stored)
	}

	// An empty secret keeps the sealed one: the diagnostic still signs in.
	if _, err := f.storages.Save(ctx, alice, service.PersonalStorageInput{
		ID: location.ID, Name: "Renommé", Enabled: true,
		Values: map[string]string{"url": f.dav.URL, "username": "alice"},
	}); err != nil {
		t.Fatalf("%+v", err)
	}

	if _, err := f.storages.Diagnose(ctx, alice, location.ID); err != nil {
		t.Fatalf("the secret was lost by an update without it: %+v", err)
	}
}

func TestPersonalStorages_OthersSeeNothing(t *testing.T) {
	f := newPersonal(t)
	ctx := context.Background()
	alice := f.principal("alice", personalRight, model.ListRule{})
	location := f.saveDAV(alice, "Mon WebDAV")

	for name, rule := range map[string]model.ListRule{
		"a role that lists locations": {Allow: []string{model.PersonalStorages, f.shared.ID}},
		"a role that allows them all": {Allow: []string{model.PersonalStorages, model.Wildcard}},
	} {
		t.Run(name, func(t *testing.T) {
			bob := f.principal("bob", rule, model.ListRule{})

			if _, err := f.storages.Get(ctx, bob, location.ID); !errors.Is(err, port.ErrNotFound) {
				t.Errorf("get: want ErrNotFound, got %v", err)
			}

			if _, err := f.storages.Diagnose(ctx, bob, location.ID); !errors.Is(err, port.ErrNotFound) {
				t.Errorf("diagnose: want ErrNotFound, got %v", err)
			}

			if _, err := f.storages.Delete(ctx, bob, location.ID); !errors.Is(err, port.ErrNotFound) {
				t.Errorf("delete: want ErrNotFound, got %v", err)
			}

			if _, err := f.storages.Save(ctx, bob, service.PersonalStorageInput{ID: location.ID, Name: "Volé"}); !errors.Is(err, port.ErrNotFound) {
				t.Errorf("save: want ErrNotFound, got %v", err)
			}

			if list, _ := f.storages.List(ctx, bob); len(list) != 0 {
				t.Errorf("bob lists %v", list)
			}

			// Picking the location of somebody else gives what a location
			// that does not exist gives.
			_, theirs := f.workspaces.Create(ctx, bob, service.CreateRequest{Name: "Intrus", StorageID: location.ID})
			_, missing := f.workspaces.Create(ctx, bob, service.CreateRequest{Name: "Intrus", StorageID: "00000000-0000-4000-8000-000000000000"})

			if theirs == nil || describe(theirs) != describe(missing) {
				t.Errorf("their location gives %v, a missing one %v", theirs, missing)
			}
		})
	}

	if f.dav.Requests() != 0 {
		t.Errorf("the WebDAV server of alice received %d requests from somebody else", f.dav.Requests())
	}
}

// describe reduces an error to what a caller can tell apart.
func describe(err error) string {
	var (
		forbidden   *service.ForbiddenError
		unavailable *service.UnavailableError
	)

	switch {
	case errors.As(err, &forbidden):
		return "forbidden " + string(forbidden.Decision.Reason)
	case errors.As(err, &unavailable):
		return "unavailable " + unavailable.Reason
	default:
		return fmt.Sprint(err)
	}
}

// A role that loses the right closes the workspaces on personal locations
// the way a withdrawn administered location closes its own: Get refuses with
// the decision of the policy, deleting still works.
func TestPersonalStorages_RightWithdrawn(t *testing.T) {
	f := newPersonal(t)
	ctx := context.Background()
	before := f.principal("alice", model.ListRule{Allow: []string{model.PersonalStorages, f.shared.ID}}, model.ListRule{})

	location := f.saveDAV(before, "Mon WebDAV")

	onPersonal, err := f.workspaces.Create(ctx, before, service.CreateRequest{Name: "Perso", StorageID: location.ID})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	onShared, err := f.workspaces.Create(ctx, before, service.CreateRequest{Name: "Partagé", StorageID: f.shared.ID})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	for name, after := range map[string]*service.Principal{
		"role":     f.principal("alice", model.ListRule{}, model.ListRule{}),
		"instance": f.principal("alice", model.ListRule{Allow: []string{model.PersonalStorages, f.shared.ID}}, model.ListRule{Deny: []string{model.PersonalStorages, f.shared.ID}}),
	} {
		t.Run(name, func(t *testing.T) {
			_, personalErr := f.workspaces.Get(ctx, after, onPersonal.Workspace.ID)
			_, sharedErr := f.workspaces.Get(ctx, after, onShared.Workspace.ID)

			var forbidden *service.ForbiddenError
			if !errors.As(personalErr, &forbidden) || describe(personalErr) != describe(sharedErr) {
				t.Fatalf("personal location gives %v, administered one %v", personalErr, sharedErr)
			}

			if _, err := f.storages.Save(ctx, after, service.PersonalStorageInput{Kind: webdav.Kind, Name: "Autre"}); !errors.As(err, &forbidden) {
				t.Errorf("save: want a refusal, got %v", err)
			}

			if _, err := f.storages.Diagnose(ctx, after, location.ID); !errors.As(err, &forbidden) {
				t.Errorf("diagnose: want a refusal, got %v", err)
			}

			if list, _ := f.storages.List(ctx, after); len(list) != 1 {
				t.Errorf("the owner no longer sees their location: %v", list)
			}
		})
	}

	withdrawn := f.principal("alice", model.ListRule{}, model.ListRule{})
	if err := f.workspaces.Delete(ctx, withdrawn, onPersonal.Workspace.ID, "Perso"); err != nil {
		t.Fatalf("delete a workspace without the right: %+v", err)
	}

	if _, err := f.storages.Delete(ctx, withdrawn, location.ID); err != nil {
		t.Fatalf("delete a location without the right: %+v", err)
	}
}

func TestPersonalStorages_WithoutEncryptionKey(t *testing.T) {
	f := newPersonal(t)
	ctx := context.Background()
	alice := f.principal("alice", personalRight, model.ListRule{})
	location := f.saveDAV(alice, "Mon WebDAV")

	created, err := f.workspaces.Create(ctx, alice, service.CreateRequest{Name: "Perso", StorageID: location.ID})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	f.factory.Sealer = &secret.Sealer{Secrets: secret.Resolver{}}
	f.storages.Sealer = f.factory.Sealer

	if err := f.storages.Available(ctx); !errors.Is(err, port.ErrNoEncryptionKey) {
		t.Errorf("available: want ErrNoEncryptionKey, got %v", err)
	}

	if _, err := f.storages.Save(ctx, alice, service.PersonalStorageInput{Kind: webdav.Kind, Name: "Autre"}); !errors.Is(err, port.ErrNoEncryptionKey) {
		t.Errorf("save: want ErrNoEncryptionKey, got %v", err)
	}

	err = f.workspaces.PutBlob(ctx, alice, created.Workspace.ID, digest("x"), strings.NewReader("x"))

	var unavailable *service.UnavailableError
	if !errors.As(err, &unavailable) || unavailable.Reason != "no_encryption_key" {
		t.Fatalf("want the location unavailable, got %v", err)
	}
}

func TestPersonalStorages_Kinds(t *testing.T) {
	f := newPersonal(t)
	ctx := context.Background()
	alice := f.principal("alice", personalRight, model.ListRule{})

	var input *service.StorageInputError

	_, err := f.storages.Save(ctx, alice, service.PersonalStorageInput{
		Kind: local.Kind, Name: "Disque du serveur", Values: map[string]string{"root": "/etc"},
	})
	if !errors.As(err, &input) {
		t.Errorf("local-server: want a refusal, got %v", err)
	}

	_, err = f.storages.Save(ctx, alice, service.PersonalStorageInput{
		Kind: webdav.Kind, Name: "En clair", Values: map[string]string{"url": strings.Replace(f.dav.URL, "https://", "http://", 1)},
	})
	if !errors.As(err, &input) {
		t.Errorf("http: want a refusal, got %v", err)
	}

	_, err = f.storages.Save(ctx, alice, service.PersonalStorageInput{
		Kind: s3.Kind, Name: "Sans secret", Values: map[string]string{"endpoint": "s3.exemple.fr", "bucket": "b"},
		Secrets: map[string]string{"access_key": "a"},
	})
	if !errors.As(err, &input) {
		t.Errorf("missing secret key: want a refusal, got %v", err)
	}

	// The reference to a secret of the instance, or the HTTP switch of the
	// administration, have no effect on a personal location.
	location := f.saveDAV(alice, "Mon WebDAV")
	stored, _ := f.store.GetStorage(ctx, location.ID)
	stored.Config["password_ref"] = "env:PERSONAL_TEST_KEY"
	stored.Config["root"] = "/etc"

	connector, err := f.factory.Open(ctx, stored)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if err := service.Diagnose(ctx, connector); err != nil {
		t.Fatalf("%+v", err)
	}
}

func TestPersonalStorages_S3(t *testing.T) {
	f := newPersonal(t)
	ctx := context.Background()
	alice := f.principal("alice", personalRight, model.ListRule{})

	remote := testkit.NewS3(t)
	f.factory.Network = testkit.LoopbackGuard(remote.TLS())

	location, err := f.storages.Save(ctx, alice, service.PersonalStorageInput{
		Kind: s3.Kind, Name: "Mon bucket", Enabled: true,
		Values:  map[string]string{"endpoint": remote.Endpoint, "bucket": "lightness", "region": "us-east-1"},
		Secrets: map[string]string{"access_key": "access", "secret_key": "secret-s3"},
	})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if _, err := f.storages.Diagnose(ctx, alice, location.ID); err != nil {
		t.Fatalf("diagnose: %+v", err)
	}

	if _, err := f.workspaces.Create(ctx, alice, service.CreateRequest{Name: "S3", StorageID: location.ID}); err != nil {
		t.Fatalf("%+v", err)
	}
}

func TestPersonalStorages_Limit(t *testing.T) {
	f := newPersonal(t)
	ctx := context.Background()
	alice := f.principal("alice", personalRight, model.ListRule{})

	for i := range model.MaxPersonalStorages {
		f.saveDAV(alice, fmt.Sprintf("Emplacement %d", i))
	}

	_, err := f.storages.Save(ctx, alice, service.PersonalStorageInput{
		Kind: webdav.Kind, Name: "Un de trop", Enabled: true,
		Values:  map[string]string{"url": f.dav.URL},
		Secrets: map[string]string{"password": davPassword},
	})
	if !errors.Is(err, port.ErrLimitReached) {
		t.Fatalf("want ErrLimitReached, got %v", err)
	}

	// Another user has their own count.
	bob := f.principal("bob", personalRight, model.ListRule{})
	f.saveDAV(bob, "Celui de bob")
}

// The guard applies when the connection opens: a location saved with an
// address of the loopback interface, which no rule lets through, fails its
// diagnostic without reaching the server.
func TestPersonalStorages_NetworkGuard(t *testing.T) {
	f := newPersonal(t)
	ctx := context.Background()
	alice := f.principal("alice", personalRight, model.ListRule{})

	f.factory.Network = &netguard.Guard{TLS: f.dav.TLS()}

	location := f.saveDAV(alice, "Interne")

	_, err := f.storages.Diagnose(ctx, alice, location.ID)
	if !errors.Is(err, netguard.ErrForbiddenAddress) {
		t.Fatalf("want the address refused, got %v", err)
	}

	if strings.Contains(fmt.Sprintf("%+v", err), davPassword) {
		t.Fatalf("the error holds the password")
	}

	if f.dav.Requests() != 0 {
		t.Fatalf("the server received %d requests", f.dav.Requests())
	}

	// An administered location keeps its behaviour: it is not guarded.
	if _, err := f.workspaces.Create(ctx, f.principal("bob", model.ListRule{Allow: []string{f.shared.ID}}, model.ListRule{}), service.CreateRequest{Name: "Local", StorageID: f.shared.ID}); err != nil {
		t.Fatalf("%+v", err)
	}
}

// The preview of a workspace reads its files from the personal location, and
// checks the right on each request.
func TestPersonalStorages_Preview(t *testing.T) {
	f := newPreviews(t)
	ctx := context.Background()

	t.Setenv("PERSONAL_TEST_KEY", strings.Repeat("ab", 32))

	dav := testkit.NewWebDAV(t, "alice", davPassword)
	factory := storage.NewFactory(secret.Resolver{}, local.Definition(), s3.Definition(), webdav.Definition())
	factory.Sealer = &secret.Sealer{Secrets: secret.Resolver{}, KeyRef: "env:PERSONAL_TEST_KEY"}
	factory.Network = testkit.LoopbackGuard(dav.TLS())
	f.service.Connectors = factory

	storages := &service.PersonalStorages{Store: f.store, Connectors: factory, Sealer: factory.Sealer, Kinds: personalKinds(factory)}

	doc := f.policy("html")
	doc.Storages = model.ListRule{Allow: []string{model.PersonalStorages}}
	f.publishPolicy(doc)

	alice := f.resolve(f.alice.User)

	location, err := storages.Save(ctx, alice, service.PersonalStorageInput{
		Kind: webdav.Kind, Name: "Mon WebDAV", Enabled: true,
		Values:  map[string]string{"url": dav.URL, "username": "alice"},
		Secrets: map[string]string{"password": davPassword},
	})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	created, err := f.service.Create(ctx, alice, service.CreateRequest{Name: "Site", StorageID: location.ID})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	f.publish(alice, created.Workspace.ID, map[string]string{"index.html": "<h1>Perso</h1>"})

	grant, err := f.previews.Issue(ctx, alice, created.Workspace.ID)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if got, err := f.read(grant.Token, "index.html"); err != nil || got != "<h1>Perso</h1>" {
		t.Fatalf("the preview gave %q, %v", got, err)
	}

	// Without the right, the same token opens nothing.
	f.publishPolicy(f.policy("html"))

	if _, err := f.read(grant.Token, "index.html"); err == nil {
		t.Fatalf("the preview still serves the files after the right was withdrawn")
	}
}
