package service_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	gormstore "github.com/bornholm/lightness/internal/adapter/gorm"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/service"
)

func newAccess(t *testing.T) (*service.Access, *gormstore.Store) {
	t.Helper()

	store, err := gormstore.Open(filepath.Join(t.TempDir(), "test.sqlite"))
	if err != nil {
		t.Fatalf("%+v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	return &service.Access{
		Identities:      store,
		Policies:        store,
		BootstrapAdmins: []string{"root@exemple.fr"},
		SessionTTL:      time.Hour,
	}, store
}

func publishRules(t *testing.T, store *gormstore.Store, rules ...model.AffiliationRule) {
	t.Helper()

	ctx := context.Background()
	if _, err := store.SaveAffiliationDraft(ctx, rules, time.Now()); err != nil {
		t.Fatalf("%+v", err)
	}
	if _, err := store.PublishAffiliationDraft(ctx, "test", time.Now()); err != nil {
		t.Fatalf("%+v", err)
	}
}

func identity(email string, verified bool) model.Identity {
	return model.Identity{Issuer: "https://forge", Subject: email, Email: email, EmailVerified: verified}
}

func TestSignIn_AC01(t *testing.T) {
	access, store := newAccess(t)
	ctx := context.Background()

	publishRules(t, store,
		model.AffiliationRule{Kind: model.SelectorEmail, Value: "l.bernard@exemple.fr", Enabled: false},
		model.AffiliationRule{Kind: model.SelectorDomain, Value: "exemple.fr", Enabled: true, Role: "analyst"},
	)

	refused := []model.Identity{
		identity("l.bernard@exemple.fr", true), // matches both rules, the refusal comes first
		identity("c.morel@exemple.fr", false),  // unverified
		identity("x@autre.example", true),      // no rule
	}
	for _, id := range refused {
		_, err := access.SignIn(ctx, id)

		var denied *service.AccessDeniedError
		if !errors.As(err, &denied) {
			t.Errorf("%s: expected an access denial, got %v", id.Email, err)
		}
	}

	token, err := access.SignIn(ctx, identity("c.morel@exemple.fr", true))
	if err != nil {
		t.Fatalf("%+v", err)
	}

	principal, err := access.Authenticate(ctx, token)
	if err != nil {
		t.Fatalf("%+v", err)
	}
	if principal.Role != "analyst" {
		t.Errorf("expected the analyst role, got %q", principal.Role)
	}
}

func TestAuthenticate_RevocationAppliesToOpenSessions(t *testing.T) {
	// IAM-03: a rule published after sign-in applies to the open session.
	access, store := newAccess(t)
	ctx := context.Background()

	publishRules(t, store, model.AffiliationRule{Kind: model.SelectorDomain, Value: "exemple.fr", Enabled: true, Role: "analyst"})

	token, err := access.SignIn(ctx, identity("c.morel@exemple.fr", true))
	if err != nil {
		t.Fatalf("%+v", err)
	}

	publishRules(t, store,
		model.AffiliationRule{Kind: model.SelectorEmail, Value: "c.morel@exemple.fr", Enabled: false},
		model.AffiliationRule{Kind: model.SelectorDomain, Value: "exemple.fr", Enabled: true, Role: "analyst"},
	)

	_, err = access.Authenticate(ctx, token)

	var denied *service.AccessDeniedError
	if !errors.As(err, &denied) {
		t.Fatalf("expected an access denial, got %v", err)
	}
}

func TestSignIn_BootstrapAdminNeedsNoRule(t *testing.T) {
	access, _ := newAccess(t)
	ctx := context.Background()

	token, err := access.SignIn(ctx, identity("Root@exemple.fr", true))
	if err != nil {
		t.Fatalf("%+v", err)
	}

	principal, err := access.Authenticate(ctx, token)
	if err != nil {
		t.Fatalf("%+v", err)
	}
	if !principal.IsAdmin() {
		t.Errorf("expected an administrator, got role %q", principal.Role)
	}

	// Unverified, the same address gets nothing.
	if _, err := access.SignIn(ctx, identity("root@exemple.fr", false)); err == nil {
		t.Errorf("an unverified bootstrap address must be refused")
	}
}

func TestAuthenticate_ExpiredAndUnknownSessions(t *testing.T) {
	access, _ := newAccess(t)
	ctx := context.Background()

	if _, err := access.Authenticate(ctx, "nope"); !errors.Is(err, service.ErrUnauthenticated) {
		t.Errorf("expected ErrUnauthenticated, got %v", err)
	}

	token, err := access.SignIn(ctx, identity("root@exemple.fr", true))
	if err != nil {
		t.Fatalf("%+v", err)
	}

	access.Now = func() time.Time { return time.Now().Add(2 * time.Hour) }

	if _, err := access.Authenticate(ctx, token); !errors.Is(err, service.ErrUnauthenticated) {
		t.Errorf("expected the session to be expired, got %v", err)
	}
}
