package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	gormstore "github.com/bornholm/lightness/internal/adapter/gorm"
	"github.com/bornholm/lightness/internal/adapter/secret"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/policy"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/internal/testkit"
)

type mcpFixture struct {
	t       *testing.T
	store   *gormstore.Store
	catalog *service.MCP
	fake    *testkit.MCPServer
	clock   time.Time
	mu      sync.Mutex
}

func newMCPFixture(t *testing.T) *mcpFixture {
	t.Helper()

	t.Setenv("MCP_PERSONAL_TEST_KEY", strings.Repeat("cd", 32))

	store, err := gormstore.Open(filepath.Join(t.TempDir(), "test.sqlite"))
	if err != nil {
		t.Fatalf("%+v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	f := &mcpFixture{t: t, store: store, fake: testkit.NewMCPServer(t), clock: time.Now()}
	f.catalog = &service.MCP{
		Store: store, Secrets: secret.Resolver{},
		Sealer: &secret.Sealer{Secrets: secret.Resolver{}, KeyRef: "env:MCP_PERSONAL_TEST_KEY"},
		Now:    f.now,
	}
	testkit.MCPLoopback(f.catalog)

	return f
}

func (f *mcpFixture) now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.clock
}

func (f *mcpFixture) advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.clock = f.clock.Add(d)
}

// user signs a person in, allowed every tool of the server "perso" or
// "forge" to the agent, or an administrator.
func (f *mcpFixture) user(name, role string) *service.Principal {
	f.t.Helper()

	user, err := f.store.UpsertUser(context.Background(), model.Identity{Issuer: "test", Subject: name, Email: name + "@exemple.fr"}, time.Now())
	if err != nil {
		f.t.Fatalf("%+v", err)
	}

	allowed := model.ListRule{Allow: []string{"perso.search", "forge.search"}}

	return &service.Principal{User: user, Role: role, CSRFToken: "csrf-of-" + name, Policies: policy.Set{
		Role: &model.Policy{Scope: model.ScopeRole, Role: role, Version: 1, Document: model.PolicyDocument{ServerToolsAgent: allowed}},
	}}
}

// ready lists the tools of a server as the administrator and approves
// search.
func (f *mcpFixture) ready(admin *service.Principal, id string) {
	f.t.Helper()

	ctx := context.Background()

	if err := f.catalog.Refresh(ctx, admin, id); err != nil {
		f.t.Fatalf("%+v", err)
	}

	tool, err := f.store.GetMCPTool(ctx, id, "search")
	if err != nil {
		f.t.Fatalf("%+v", err)
	}

	if err := f.catalog.ApproveTool(ctx, id, "search", tool.Fingerprint, service.EffectRead, nil); err != nil {
		f.t.Fatalf("%+v", err)
	}
}

func (f *mcpFixture) search(principal *service.Principal, tool string) error {
	_, err := f.catalog.Invoke(context.Background(), service.MCPCall{
		Tool: tool, Arguments: json.RawMessage(`{"query":"facture"}`), CorrelationID: "c", Principal: principal,
	})

	return err
}

func reauth(err error) bool {
	var failure *service.RemoteFailure

	return errors.As(err, &failure) && failure.Kind == service.RemoteReauth
}

// Each user sends their own key and nobody else's, a user without a key is
// not offered the tools, and the key is sealed at rest.
func TestMCPPersonal_UserKeyIsolation(t *testing.T) {
	f := newMCPFixture(t)
	ctx := context.Background()

	admin, alice, bob := f.user("root", model.RoleAdmin), f.user("alice", "analyst"), f.user("bob", "analyst")

	f.fake.RequireAuthorization(func(header http.Header) bool {
		return header.Get("Authorization") == "Bearer key-root" || header.Get("Authorization") == "Bearer key-alice"
	})

	server := &model.MCPServer{ID: "perso", URL: f.fake.Endpoint, AuthMode: model.MCPAuthUserKey, Enabled: true}

	if err := f.catalog.SaveServer(ctx, server, true); err != nil {
		t.Fatalf("%+v", err)
	}

	var refresh *service.RefreshError
	if err := f.catalog.Refresh(ctx, admin, "perso"); !errors.As(err, &refresh) {
		t.Fatalf("a refresh without the key of the administrator answered %v", err)
	}

	if _, err := f.catalog.SetUserKey(ctx, admin, "perso", "key-root"); err != nil {
		t.Fatalf("%+v", err)
	}

	f.ready(admin, "perso")

	tools, err := f.catalog.Tools(ctx, alice)
	if err != nil || len(tools) != 1 || !tools[0].Unlinked {
		t.Fatalf("the tools of alice without a key are %+v (%v)", tools, err)
	}

	if err := f.search(alice, "perso.search"); !reauth(err) {
		t.Fatalf("a call without a key answered %v", err)
	}

	if _, err := f.catalog.SetUserKey(ctx, alice, "perso", " key-alice\n"); err != nil {
		t.Fatalf("%+v", err)
	}

	if _, err := f.catalog.SetUserKey(ctx, bob, "perso", "key-bob"); err != nil {
		t.Fatalf("%+v", err)
	}

	if tools, _ := f.catalog.Tools(ctx, alice); len(tools) != 1 || tools[0].Unlinked {
		t.Fatalf("the tools of alice with a key are %+v", tools)
	}

	if err := f.search(alice, "perso.search"); err != nil {
		t.Fatalf("%+v", err)
	}

	// Bob has a key the server refuses: reauth_required, never the key of
	// alice nor the one of the administrator.
	if err := f.search(bob, "perso.search"); !reauth(err) {
		t.Fatalf("a refused key answered %v", err)
	}

	var sent []string
	for _, request := range f.fake.Requests() {
		sent = append(sent, request.Get("Authorization"))
	}

	calls := f.fake.Calls()
	if len(calls) != 1 || calls[0].Headers.Get("Authorization") != "Bearer key-alice" {
		t.Fatalf("the server ran %+v", calls)
	}

	if last := sent[len(sent)-1]; last != "Bearer key-bob" {
		t.Errorf("the call of bob carried %q", last)
	}

	if _, err := f.catalog.TestConnection(ctx, bob, "perso"); !errors.As(err, new(*service.MCPReauthError)) {
		t.Errorf("the test of a refused key answered %v", err)
	}

	stored, err := f.store.GetMCPCredential(ctx, alice.User.ID, "perso")
	if err != nil || len(stored.Key) == 0 || strings.Contains(string(stored.Key), "key-alice") {
		t.Fatalf("the key of alice is stored as %q (%v)", stored.Key, err)
	}

	// A key a header cannot carry is refused.
	var config *service.MCPConfigError
	if _, err := f.catalog.SetUserKey(ctx, alice, "perso", "clé\r\nX-Admin: 1"); !errors.As(err, &config) {
		t.Errorf("a key with a line break answered %v", err)
	}

	// Removing the key applies to the next call.
	if _, err := f.catalog.RemoveCredential(ctx, alice, "perso"); err != nil {
		t.Fatalf("%+v", err)
	}

	if err := f.search(alice, "perso.search"); !reauth(err) {
		t.Fatalf("a call after the removal answered %v", err)
	}

	// Deleting the server deletes the keys of its users.
	if err := f.catalog.DeleteServer(ctx, "perso"); err != nil {
		t.Fatalf("%+v", err)
	}

	for _, principal := range []*service.Principal{admin, bob} {
		if held, err := f.store.ListMCPCredentials(ctx, principal.User.ID); err != nil || len(held) != 0 {
			t.Errorf("credentials outlived the server: %+v (%v)", held, err)
		}
	}
}

// link runs the oauth_user flow of a principal against the fake
// authorization server.
func (f *mcpFixture) link(principal *service.Principal, id string) {
	f.t.Helper()

	const redirect = "https://lightness.exemple.fr/mcp/forge/callback"

	target, err := f.catalog.BeginAuthorization(context.Background(), principal, id, redirect)
	if err != nil {
		f.t.Fatalf("%+v", err)
	}

	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	res, err := client.Get(target)
	if err != nil {
		f.t.Fatalf("%+v", err)
	}
	res.Body.Close()

	callback, err := url.Parse(res.Header.Get("Location"))
	if err != nil || callback.Query().Get("code") == "" {
		f.t.Fatalf("the authorization endpoint answered %d %q", res.StatusCode, res.Header.Get("Location"))
	}

	if _, err := f.catalog.CompleteAuthorization(context.Background(), principal, id, callback.Query().Get("state"), callback.Query().Get("code"), redirect); err != nil {
		f.t.Fatalf("%+v", err)
	}
}

// slowRenewal holds each renewal once Google, or another, has answered it.
type slowRenewal struct {
	port.UserOAuth
	answered, release chan struct{}
}

func (s slowRenewal) Refresh(ctx context.Context, client port.OAuthRequest, refreshToken string) (*port.OAuthToken, error) {
	token, err := s.UserOAuth.Refresh(ctx, client, refreshToken)
	s.answered <- struct{}{}
	<-s.release

	return token, err
}

// An account removed while its token is renewed stays removed.
func TestMCPPersonal_RemovedDuringARenewal(t *testing.T) {
	f := newMCPFixture(t)
	admin, alice := f.user("root", model.RoleAdmin), f.user("alice", "analyst")
	auth := testkit.NewAuthServer(t, "lightness-mcp", f.fake.Endpoint)
	f.fake.RequireAuthorization(auth.Bearer)

	server := &model.MCPServer{
		ID: "forge", URL: f.fake.Endpoint, AuthMode: model.MCPAuthOAuthUser, Enabled: true,
		OAuth: model.OAuthClient{AuthURL: auth.AuthURL(), TokenURL: auth.TokenURL(), ClientID: "lightness-mcp"},
	}
	if err := f.catalog.SaveServer(t.Context(), server, true); err != nil {
		t.Fatalf("%+v", err)
	}
	auth.Grant("root")
	f.link(admin, "forge")
	f.ready(admin, "forge")
	auth.Grant("alice")
	f.link(alice, "forge")

	slow := slowRenewal{f.catalog.OAuth, make(chan struct{}), make(chan struct{})}
	f.catalog.OAuth = slow
	f.advance(2 * time.Hour)

	var wg sync.WaitGroup
	wg.Go(func() { _ = f.search(alice, "forge.search") })
	<-slow.answered

	removed := make(chan error, 1)
	wg.Go(func() {
		_, err := f.catalog.RemoveCredential(t.Context(), alice, "forge")
		removed <- err
	})
	// Without the wait, the removal ends here, and the renewal writes after it.
	select {
	case err := <-removed:
		t.Errorf("the removal did not wait for the renewal: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(slow.release)
	wg.Wait()

	if _, err := f.catalog.Store.GetMCPCredential(t.Context(), alice.User.ID, "forge"); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("the account is still linked: %v", err)
	}
}

// A token renewed while the administrator gives the server another address is
// not kept: the new address would receive it.
func TestMCPPersonal_ServerChangedDuringARenewal(t *testing.T) {
	for name, change := range map[string]func(*mcpFixture, *model.MCPServer) error{
		"address": func(f *mcpFixture, server *model.MCPServer) error {
			moved := *server
			moved.URL = "https://ailleurs.exemple.fr/mcp"

			return f.catalog.SaveServer(context.Background(), &moved, false)
		},
		"mode": func(f *mcpFixture, server *model.MCPServer) error {
			changed := *server
			changed.AuthMode, changed.OAuth = model.MCPAuthUserKey, model.OAuthClient{}

			return f.catalog.SaveServer(context.Background(), &changed, false)
		},
		"client": func(f *mcpFixture, server *model.MCPServer) error {
			changed := *server
			changed.OAuth.ClientID = "another"

			return f.catalog.SaveServer(context.Background(), &changed, false)
		},
		"removal": func(f *mcpFixture, server *model.MCPServer) error {
			return f.catalog.DeleteServer(context.Background(), server.ID)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newMCPFixture(t)
			admin, alice := f.user("root", model.RoleAdmin), f.user("alice", "analyst")
			auth := testkit.NewAuthServer(t, "lightness-mcp", f.fake.Endpoint)
			f.fake.RequireAuthorization(auth.Bearer)

			server := &model.MCPServer{
				ID: "forge", URL: f.fake.Endpoint, AuthMode: model.MCPAuthOAuthUser, Enabled: true,
				OAuth: model.OAuthClient{AuthURL: auth.AuthURL(), TokenURL: auth.TokenURL(), ClientID: "lightness-mcp"},
			}
			if err := f.catalog.SaveServer(t.Context(), server, true); err != nil {
				t.Fatalf("%+v", err)
			}
			auth.Grant("root")
			f.link(admin, "forge")
			f.ready(admin, "forge")
			auth.Grant("alice")
			f.link(alice, "forge")

			// A link under way brings back a code of the former server.
			const redirect = "https://lightness.exemple.fr/mcp/forge/callback"
			target, err := f.catalog.BeginAuthorization(t.Context(), admin, "forge", redirect)
			if err != nil {
				t.Fatalf("%+v", err)
			}
			asked, err := url.Parse(target)
			if err != nil {
				t.Fatal(err)
			}

			slow := slowRenewal{f.catalog.OAuth, make(chan struct{}), make(chan struct{})}
			f.catalog.OAuth = slow
			f.advance(2 * time.Hour)
			calls := len(f.fake.Calls())

			searched := make(chan error, 1)
			go func() { searched <- f.search(alice, "forge.search") }()
			<-slow.answered

			// The administrator does not wait for the renewal.
			if err := change(f, server); err != nil {
				t.Errorf("%+v", err)
			}
			close(slow.release)

			if err := <-searched; !reauth(err) {
				t.Errorf("the call answered %v", err)
			}
			if len(f.fake.Calls()) != calls {
				t.Error("the call went out")
			}
			if _, err := f.store.GetMCPCredential(t.Context(), alice.User.ID, "forge"); !errors.Is(err, port.ErrNotFound) {
				t.Errorf("the token was kept: %v", err)
			}
			if _, err := f.catalog.CompleteAuthorization(t.Context(), admin, "forge", asked.Query().Get("state"), "code", redirect); !errors.Is(err, service.ErrAuthorizationFlow) {
				t.Errorf("the link under way answered %v", err)
			}
		})
	}
}

// slowListing holds a listing of tools once the server has answered it.
type slowListing struct {
	port.MCPClient
	answered, release chan struct{}
}

func (s slowListing) ListTools(ctx context.Context, endpoint port.MCPEndpoint) ([]port.MCPToolDescription, error) {
	tools, err := s.MCPClient.ListTools(ctx, endpoint)
	s.answered <- struct{}{}
	<-s.release

	return tools, err
}

// A listing that ends after the administrator changed or removed the server
// does not bring the former declaration back.
func TestMCP_ServerChangedDuringARefresh(t *testing.T) {
	f := newMCPFixture(t)
	admin := f.user("root", model.RoleAdmin)

	refresh := func(during func() error, outdated bool) {
		t.Helper()

		client := f.catalog.Client
		slow := slowListing{client, make(chan struct{}), make(chan struct{})}
		f.catalog.Client = slow

		done := make(chan error, 1)
		go func() { done <- f.catalog.Refresh(context.Background(), admin, "forge") }()
		<-slow.answered
		if err := during(); err != nil {
			t.Errorf("%+v", err)
		}
		close(slow.release)
		if err := <-done; errors.As(err, new(*service.RefreshError)) != outdated || err != nil && !outdated {
			t.Errorf("the listing answered %v", err)
		}
		f.catalog.Client = client
	}

	server := &model.MCPServer{ID: "forge", URL: f.fake.Endpoint, AuthMode: model.MCPAuthNone, Enabled: true}
	if err := f.catalog.SaveServer(t.Context(), server, true); err != nil {
		t.Fatalf("%+v", err)
	}

	refresh(func() error { return f.catalog.SetEnabled(context.Background(), "forge", false) }, false)
	if got, err := f.store.GetMCPServer(t.Context(), "forge"); err != nil || got.Enabled || got.RefreshedAt == nil {
		t.Errorf("after a stop: %+v, %v", got, err)
	}

	const elsewhere = "https://ailleurs.exemple.fr/mcp"
	refresh(func() error {
		moved := *server
		moved.URL = elsewhere

		return f.catalog.SaveServer(context.Background(), &moved, false)
	}, true)
	if got, err := f.store.GetMCPServer(t.Context(), "forge"); err != nil || got.URL != elsewhere {
		t.Errorf("after a move: %+v, %v", got, err)
	}

	back := *server
	if err := f.catalog.SaveServer(t.Context(), &back, false); err != nil {
		t.Fatalf("%+v", err)
	}
	refresh(func() error { return f.catalog.DeleteServer(context.Background(), "forge") }, true)
	if got, err := f.store.GetMCPServer(t.Context(), "forge"); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("after a removal: %+v, %v", got, err)
	}
	if tools, err := f.store.ListMCPTools(t.Context(), "forge"); err != nil || len(tools) != 0 {
		t.Errorf("tools outlived the server: %+v, %v", tools, err)
	}
}

// changingSealer runs change while a key is sealed, before it is stored.
type changingSealer struct {
	port.SecretSealer
	change func()
}

func (s changingSealer) Seal(ctx context.Context, plain string) ([]byte, error) {
	s.change()

	return s.SecretSealer.Seal(ctx, plain)
}

// A key typed for a server that changes meanwhile is refused on the page.
func TestMCPPersonal_ServerChangedWhileAKeyIsTyped(t *testing.T) {
	f := newMCPFixture(t)
	admin := f.user("root", model.RoleAdmin)

	server := &model.MCPServer{ID: "perso", URL: f.fake.Endpoint, AuthMode: model.MCPAuthUserKey, Enabled: true}
	if err := f.catalog.SaveServer(t.Context(), server, true); err != nil {
		t.Fatalf("%+v", err)
	}

	f.catalog.Sealer = changingSealer{f.catalog.Sealer, func() {
		moved := *server
		moved.URL = "https://ailleurs.exemple.fr/mcp"
		if err := f.catalog.SaveServer(context.Background(), &moved, false); err != nil {
			t.Errorf("%+v", err)
		}
	}}

	if _, err := f.catalog.SetUserKey(t.Context(), admin, "perso", "key-root"); !errors.As(err, new(*service.MCPConfigError)) {
		t.Errorf("the key answered %v", err)
	}
	if _, err := f.store.GetMCPCredential(t.Context(), admin.User.ID, "perso"); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("the key was kept: %v", err)
	}
}

// A token about to expire is renewed once, however many calls need it at
// the same time. A refused renewal is reauth_required, with no fallback.
func TestMCPPersonal_OAuthRenewal(t *testing.T) {
	f := newMCPFixture(t)
	ctx := context.Background()

	admin, alice := f.user("root", model.RoleAdmin), f.user("alice", "analyst")

	auth := testkit.NewAuthServer(t, "lightness-mcp", f.fake.Endpoint)
	f.fake.RequireAuthorization(auth.Bearer)

	server := &model.MCPServer{
		ID: "forge", URL: f.fake.Endpoint, AuthMode: model.MCPAuthOAuthUser, Enabled: true,
		OAuth: model.OAuthClient{AuthURL: auth.AuthURL(), TokenURL: auth.TokenURL(), ClientID: "lightness-mcp"},
	}

	if err := f.catalog.SaveServer(ctx, server, true); err != nil {
		t.Fatalf("%+v", err)
	}

	auth.Grant("root")
	f.link(admin, "forge")
	f.ready(admin, "forge")

	auth.Grant("alice")
	f.link(alice, "forge")

	if err := f.search(alice, "forge.search"); err != nil {
		t.Fatalf("%+v", err)
	}

	f.advance(2 * time.Hour)

	var wg sync.WaitGroup

	errs := make([]error, 8)
	for i := range errs {
		wg.Add(1)

		go func() {
			defer wg.Done()

			errs[i] = f.search(alice, "forge.search")
		}()
	}

	wg.Wait()

	for _, err := range errs {
		if err != nil {
			t.Fatalf("a call during the renewal answered %v", err)
		}
	}

	if auth.Refreshes() != 1 {
		t.Fatalf("the token was renewed %d times", auth.Refreshes())
	}

	for _, call := range f.fake.Calls() {
		if holder, _ := auth.Holder(strings.TrimPrefix(call.Headers.Get("Authorization"), "Bearer ")); holder != "alice" {
			t.Fatalf("a call of alice carried a token of %q", holder)
		}
	}

	// A state is good once.
	if _, err := f.catalog.CompleteAuthorization(ctx, alice, "forge", "state-never-issued", "code", "https://lightness.exemple.fr/mcp/forge/callback"); !errors.Is(err, service.ErrAuthorizationFlow) {
		t.Errorf("an unknown state answered %v", err)
	}

	// An outage of the authorization server is not a refusal: the account
	// stays linked, and the next call renews the token.
	f.advance(2 * time.Hour)
	auth.Outage(true)

	if err := f.search(alice, "forge.search"); err == nil || reauth(err) {
		t.Fatalf("a renewal during an outage answered %v", err)
	}

	auth.Outage(false)

	if err := f.search(alice, "forge.search"); err != nil {
		t.Fatalf("the renewal after the outage answered %v", err)
	}

	f.advance(2 * time.Hour)
	auth.FailRefresh(true)

	calls := len(f.fake.Calls())

	if err := f.search(alice, "forge.search"); !reauth(err) {
		t.Fatalf("a refused renewal answered %v", err)
	}

	if len(f.fake.Calls()) != calls {
		t.Fatalf("a call went out after a refused renewal")
	}
}
