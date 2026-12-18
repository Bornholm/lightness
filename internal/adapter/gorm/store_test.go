package gorm

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()

	store, err := Open(filepath.Join(t.TempDir(), "test.sqlite"))
	if err != nil {
		t.Fatalf("%+v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	return store
}

func TestUpsertUser_KeyIsIssuerAndSubject(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	now := time.Now()

	first, err := store.UpsertUser(ctx, model.Identity{Issuer: "https://forge", Subject: "42", Email: "a@exemple.fr"}, now)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	// Same person, new email: still the same user.
	second, err := store.UpsertUser(ctx, model.Identity{Issuer: "https://forge", Subject: "42", Email: "b@exemple.fr"}, now)
	if err != nil {
		t.Fatalf("%+v", err)
	}
	if second.ID != first.ID || second.Email != "b@exemple.fr" {
		t.Errorf("expected the same user with a refreshed email, got %+v", second)
	}

	// Same email, other issuer: another user.
	third, err := store.UpsertUser(ctx, model.Identity{Issuer: "https://other", Subject: "42", Email: "b@exemple.fr"}, now)
	if err != nil {
		t.Fatalf("%+v", err)
	}
	if third.ID == first.ID {
		t.Errorf("a different issuer must give a different user")
	}
}

func TestAffiliation_DraftThenPublish(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	now := time.Now()

	if _, err := store.PublishedAffiliation(ctx); !errors.Is(err, port.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}

	rules := []model.AffiliationRule{{Kind: model.SelectorDomain, Value: "exemple.fr", Enabled: true, Role: "analyst"}}

	draft, err := store.SaveAffiliationDraft(ctx, rules, now)
	if err != nil {
		t.Fatalf("%+v", err)
	}
	if draft.Version != 1 {
		t.Errorf("expected version 1, got %d", draft.Version)
	}

	// A draft does not apply.
	if _, err := store.PublishedAffiliation(ctx); !errors.Is(err, port.ErrNotFound) {
		t.Fatalf("a draft must not be visible as published, got %v", err)
	}

	if _, err := store.PublishAffiliationDraft(ctx, "admin", now); err != nil {
		t.Fatalf("%+v", err)
	}

	published, err := store.PublishedAffiliation(ctx)
	if err != nil {
		t.Fatalf("%+v", err)
	}
	if published.Version != 1 || len(published.Rules) != 1 || published.Rules[0].Role != "analyst" {
		t.Errorf("unexpected published set: %+v", published)
	}

	// The next draft takes the next number and leaves version 1 in force.
	next, err := store.SaveAffiliationDraft(ctx, nil, now)
	if err != nil {
		t.Fatalf("%+v", err)
	}
	if next.Version != 2 {
		t.Errorf("expected version 2, got %d", next.Version)
	}

	published, _ = store.PublishedAffiliation(ctx)
	if published.Version != 1 {
		t.Errorf("version 1 should still apply, got %d", published.Version)
	}
}

func TestPolicy_VersionsArePerScopeAndRole(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	now := time.Now()

	doc := model.PolicyDocument{Models: model.ListRule{Allow: []string{"m1"}}}

	if _, err := store.SavePolicyDraft(ctx, model.ScopeRole, "analyst", doc, now); err != nil {
		t.Fatalf("%+v", err)
	}
	if _, err := store.PublishPolicyDraft(ctx, model.ScopeRole, "analyst", "admin", now); err != nil {
		t.Fatalf("%+v", err)
	}

	got, err := store.PublishedPolicy(ctx, model.ScopeRole, "analyst")
	if err != nil {
		t.Fatalf("%+v", err)
	}
	if got.Version != 1 || len(got.Document.Models.Allow) != 1 {
		t.Errorf("unexpected policy: %+v", got)
	}

	if _, err := store.PublishedPolicy(ctx, model.ScopeRole, "guest"); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("another role has no policy, got %v", err)
	}

	instance, err := store.SavePolicyDraft(ctx, model.ScopeInstance, "ignored", model.PolicyDocument{}, now)
	if err != nil {
		t.Fatalf("%+v", err)
	}
	if instance.Version != 1 || instance.Role != "" {
		t.Errorf("unexpected instance draft: %+v", instance)
	}
}

// The two directions of an overlap count only within one location: the
// condition on the location holds for both.
func TestFolderOverlaps_StaysInItsLocation(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	folder := "equipe/notes-abc123"
	if err := store.CreateWorkspace(ctx, &model.Workspace{ID: "w1", OwnerID: "u1", Name: "Notes", StorageID: "s1", Status: model.WorkspaceActive, Folder: &folder}); err != nil {
		t.Fatalf("%+v", err)
	}

	cases := []struct {
		storage, folder string
		ancestors       []string
		want            bool
	}{
		{"s1", "equipe/notes-abc123/sous-def456", []string{"equipe", "equipe/notes-abc123"}, true},
		{"s1", "equipe", nil, true},
		{"s1", "autre/notes-def456", []string{"autre"}, false},
		{"s2", "equipe/notes-abc123/sous-def456", []string{"equipe", "equipe/notes-abc123"}, false},
		{"s2", "equipe", nil, false},
	}

	for _, c := range cases {
		got, err := store.FolderOverlaps(ctx, c.storage, c.folder, c.ancestors)
		if err != nil {
			t.Fatalf("%+v", err)
		}
		if got != c.want {
			t.Errorf("%s %s: got %v, want %v", c.storage, c.folder, got, c.want)
		}
	}

	// Deleted, its folder still counts until the cleanup released it.
	deleted := "archive/vieux-def456"
	if err := store.CreateWorkspace(ctx, &model.Workspace{ID: "w2", OwnerID: "u1", Name: "Vieux", StorageID: "s1", Status: model.WorkspaceDeleted, Folder: &deleted}); err != nil {
		t.Fatalf("%+v", err)
	}

	if got, _ := store.FolderOverlaps(ctx, "s1", "archive/vieux-def456/sous-ghi789", []string{"archive", "archive/vieux-def456"}); !got {
		t.Errorf("the folder of a deleted workspace was free before its cleanup")
	}

	if err := store.ReleaseFolder(ctx, "w2"); err != nil {
		t.Fatalf("%+v", err)
	}

	if got, _ := store.FolderOverlaps(ctx, "s1", "archive/vieux-def456/sous-ghi789", []string{"archive", "archive/vieux-def456"}); got {
		t.Errorf("the released folder still counts")
	}
}
