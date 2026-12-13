package service_test

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
)

type previewFixture struct {
	*wsFixture
	access     *service.Access
	extensions *service.Extensions
	previews   *service.Previews
	now        time.Time
}

func (f *previewFixture) publishPolicy(doc model.PolicyDocument) {
	f.t.Helper()

	ctx := context.Background()
	if _, err := f.store.SavePolicyDraft(ctx, model.ScopeRole, "analyst", doc, time.Now()); err != nil {
		f.t.Fatalf("%+v", err)
	}
	if _, err := f.store.PublishPolicyDraft(ctx, model.ScopeRole, "analyst", "test", time.Now()); err != nil {
		f.t.Fatalf("%+v", err)
	}
}

func (f *previewFixture) policy(extensions ...string) model.PolicyDocument {
	doc := f.policies.Role.Document
	doc.Extensions = model.ListRule{Allow: extensions}

	return doc
}

// principal resolves a person the way the server does, from the published
// rules and policies.
func (f *previewFixture) resolve(user *model.User) *service.Principal {
	f.t.Helper()

	principal, err := f.access.PrincipalFor(context.Background(), user.ID)
	if err != nil {
		f.t.Fatalf("%+v", err)
	}

	return principal
}

func newPreviews(t *testing.T) *previewFixture {
	t.Helper()

	f := &previewFixture{wsFixture: newWorkspaces(t), now: time.Now()}
	f.access = &service.Access{Identities: f.store, Policies: f.store, SessionTTL: time.Hour}
	f.extensions = &service.Extensions{Store: f.store}
	f.previews = &service.Previews{Access: f.access, Workspaces: f.service, Extensions: f.extensions, Now: func() time.Time { return f.now }}

	publishRules(t, f.store, model.AffiliationRule{Kind: model.SelectorDomain, Value: "exemple.fr", Enabled: true, Role: "analyst"})
	f.publishPolicy(f.policy("html"))

	ctx := context.Background()

	extension, err := f.extensions.Install(ctx, packExtension(t, map[string]any{
		"id": "html", "name": "Pages HTML", "version": "1.0.0", "sdk": "1", "entry": "index.html",
		"capabilities":  []string{"viewers", "preview"},
		"contributions": map[string]any{"viewers": []any{map[string]any{"id": "html", "title": "Page", "suffixes": []string{".html"}}}},
	}))
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if err := f.extensions.Approve(ctx, extension.ID); err != nil {
		t.Fatalf("%+v", err)
	}

	return f
}

func (f *previewFixture) publish(p *service.Principal, workspaceID string, files map[string]string) {
	f.t.Helper()

	held := f.lease(p, workspaceID, "tab", true)
	batch := model.Batch{OperationID: "op-" + workspaceID, BaseRevision: held.Revision, LeaseEpoch: held.Epoch}

	for path, content := range files {
		batch.Upserts = append(batch.Upserts, f.upload(p, workspaceID, path, content, model.OriginHuman))
	}

	if _, err := f.service.Commit(context.Background(), p, workspaceID, batch); err != nil {
		f.t.Fatalf("%+v", err)
	}
}

func (f *previewFixture) read(token, path string) (string, error) {
	f.t.Helper()

	file, err := f.previews.Open(context.Background(), token, path)
	if err != nil {
		return "", err
	}
	defer file.Content.Close()

	data, err := io.ReadAll(file.Content)
	if err != nil {
		f.t.Fatalf("%+v", err)
	}

	return string(data), nil
}

func TestPreview_ServesThePublishedFilesOfOneWorkspace(t *testing.T) {
	f := newPreviews(t)
	ctx := context.Background()

	alice, bob := f.resolve(f.alice.User), f.resolve(f.bob.User)
	mine := f.create(alice, "Site")
	theirs := f.create(bob, "Autre")

	f.publish(alice, mine.ID, map[string]string{"index.html": "<h1>Accueil</h1>", "docs/index.html": "<h1>Docs</h1>", "style.css": "h1{}"})
	f.publish(bob, theirs.ID, map[string]string{"secret.html": "secret"})

	grant, err := f.previews.Issue(ctx, alice, mine.ID)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if len(grant.Token) != 43 || !grant.ExpiresAt.Equal(f.now.Add(time.Hour)) {
		t.Errorf("unexpected grant: %d characters, expires at %v", len(grant.Token), grant.ExpiresAt)
	}

	for path, want := range map[string]string{"": "<h1>Accueil</h1>", "index.html": "<h1>Accueil</h1>", "docs/": "<h1>Docs</h1>", "style.css": "h1{}"} {
		if got, err := f.read(grant.Token, path); err != nil || got != want {
			t.Errorf("%q gave %q, %v", path, got, err)
		}
	}

	// Nothing out of the workspace, nor out of its published files.
	for _, path := range []string{"secret.html", "docs", "../" + theirs.ID + "/secret.html", "/index.html", "docs/../index.html", "./index.html", "a//index.html", "..", "missing.html"} {
		if _, err := f.read(grant.Token, path); !errors.Is(err, port.ErrNotFound) {
			t.Errorf("%q: want not found, got %v", path, err)
		}
	}

	// Someone else's workspace gives no token.
	if _, err := f.previews.Issue(ctx, bob, mine.ID); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("bob got a token for the workspace of alice: %v", err)
	}

	// A token of bob opens bob's workspace only.
	other, err := f.previews.Issue(ctx, bob, theirs.ID)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if _, err := f.read(other.Token, "index.html"); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("the token of bob opened the files of alice: %v", err)
	}

	for _, token := range []string{"", "inconnu", grant.Token + "x"} {
		if _, err := f.read(token, "index.html"); !errors.Is(err, port.ErrNotFound) {
			t.Errorf("token %q: want not found, got %v", token, err)
		}
	}
}

func TestPreview_TokensExpireAndRightsAreCheckedEachTime(t *testing.T) {
	f := newPreviews(t)
	ctx := context.Background()

	alice := f.resolve(f.alice.User)
	ws := f.create(alice, "Site")
	f.publish(alice, ws.ID, map[string]string{"index.html": "ok"})

	issue := func() string {
		t.Helper()

		grant, err := f.previews.Issue(ctx, alice, ws.ID)
		if err != nil {
			t.Fatalf("%+v", err)
		}

		return grant.Token
	}

	served := func(token string) bool {
		_, err := f.read(token, "index.html")
		if err != nil && !errors.Is(err, port.ErrNotFound) {
			t.Fatalf("%+v", err)
		}

		return err == nil
	}

	// An hour, not a second more.
	token := issue()
	f.now = f.now.Add(59 * time.Minute)

	if !served(token) {
		t.Fatal("a token of 59 minutes was refused")
	}

	f.now = f.now.Add(time.Minute)
	if served(token) {
		t.Error("an expired token was served")
	}

	// The policy no longer allows the extension that asks for previews.
	token = issue()
	f.publishPolicy(f.policy())

	if served(token) {
		t.Error("a token was served after the extension was withdrawn from the role")
	}

	// The role loses the storage of the workspace.
	f.publishPolicy(f.policy("html"))

	token = issue()
	doc := f.policy("html")
	doc.Storages = model.ListRule{}
	f.publishPolicy(doc)

	if served(token) {
		t.Error("a token was served after the role lost the storage of the workspace")
	}

	// The person loses the affiliation.
	f.publishPolicy(f.policy("html"))

	token = issue()
	publishRules(t, f.store, model.AffiliationRule{Kind: model.SelectorDomain, Value: "exemple.fr", Enabled: false})

	if served(token) {
		t.Error("a token was served after the affiliation was withdrawn")
	}

	// The extension is disabled for everyone.
	publishRules(t, f.store, model.AffiliationRule{Kind: model.SelectorDomain, Value: "exemple.fr", Enabled: true, Role: "analyst"})

	token = issue()
	if err := f.extensions.Disable(ctx, "html"); err != nil {
		t.Fatalf("%+v", err)
	}

	if served(token) {
		t.Error("a token was served after the extension was disabled")
	}
}

// X-05: no extension with the capability preview, no token.
func TestPreview_NeedsAnExtensionWithTheCapability(t *testing.T) {
	f := newPreviews(t)
	ctx := context.Background()

	alice := f.resolve(f.alice.User)
	ws := f.create(alice, "Site")

	f.publishPolicy(f.policy())

	var forbidden *service.ForbiddenError
	if _, err := f.previews.Issue(ctx, f.resolve(f.alice.User), ws.ID); !errors.As(err, &forbidden) {
		t.Errorf("want a refusal, got %v", err)
	}
}

func TestPreview_GrantsAreBounded(t *testing.T) {
	f := newPreviews(t)
	f.previews.Max = 40
	ctx := context.Background()

	alice, bob := f.resolve(f.alice.User), f.resolve(f.bob.User)
	mine, theirs := f.create(alice, "Site"), f.create(bob, "Autre")

	var first string

	for i := range 50 {
		f.now = f.now.Add(time.Second)

		grant, err := f.previews.Issue(ctx, alice, mine.ID)
		if err != nil {
			t.Fatalf("%+v", err)
		}

		if i == 0 {
			first = grant.Token
		}
	}

	// One person keeps 32 grants: the oldest went first.
	if n := f.previews.Len(); n != 32 {
		t.Errorf("alice holds %d grants", n)
	}

	if _, err := f.read(first, "index.html"); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("the oldest grant should be gone: %v", err)
	}

	for range 20 {
		f.now = f.now.Add(time.Second)
		if _, err := f.previews.Issue(ctx, bob, theirs.ID); err != nil {
			t.Fatalf("%+v", err)
		}
	}

	if n := f.previews.Len(); n != 40 {
		t.Errorf("the process holds %d grants, more than its bound", n)
	}

	// Expired grants are forgotten at the next issue.
	f.now = f.now.Add(2 * time.Hour)
	if _, err := f.previews.Issue(ctx, bob, theirs.ID); err != nil {
		t.Fatalf("%+v", err)
	}

	if n := f.previews.Len(); n != 1 {
		t.Errorf("%d grants remain after the others expired", n)
	}
}
