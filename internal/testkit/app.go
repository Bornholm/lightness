package testkit

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gormstore "github.com/bornholm/lightness/internal/adapter/gorm"
	"github.com/bornholm/lightness/internal/adapter/identity"
	"github.com/bornholm/lightness/internal/adapter/secret"
	"github.com/bornholm/lightness/internal/config"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	httpserver "github.com/bornholm/lightness/internal/http"
	"github.com/bornholm/lightness/internal/setup"
)

// AdminEmail is the bootstrap administrator of every test application.
const AdminEmail = "root@exemple.fr"

// App is a running lightness server with a fake identity provider.
type App struct {
	T      *testing.T
	Server *httptest.Server
	Store  *gormstore.Store
	IdP    *IdP
	Conf   *config.Config
	// StopSteps ends the steps under way and waits for them.
	StopSteps func()
}

// NewApp starts a server on a fresh database. Customize receives the options
// before the server is built.
func NewApp(t *testing.T, customize ...func(app *App, opts *httpserver.Options)) *App {
	t.Helper()

	t.Setenv("LIGHTNESS_TEST_TOKEN_KEY", strings.Repeat("ab", 32))

	app := &App{T: t, IdP: NewIdP(t)}

	var handler http.Handler

	app.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(app.Server.Close)

	app.Conf = &config.Config{
		HTTP:                  config.HTTP{BaseURL: app.Server.URL},
		Session:               config.Session{TTL: time.Hour},
		BootstrapAdmins:       []string{AdminEmail},
		TokenEncryptionKeyRef: "env:LIGHTNESS_TEST_TOKEN_KEY",
	}

	store, err := gormstore.Open(filepath.Join(t.TempDir(), "lightness.sqlite"))
	if err != nil {
		t.Fatalf("%+v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	app.Store = store

	idps := []port.IdentityProvider{identity.NewOIDC(identity.OIDCOptions{
		Name: "forge", Label: "Forge", Issuer: app.IdP.Issuer(), ClientID: "lightness", ClientSecret: "secret",
	})}

	opts := setup.Options(app.Conf, store, secret.Resolver{}, idps)
	for _, fn := range customize {
		fn(app, &opts)
	}

	server, err := httpserver.New(opts)
	if err != nil {
		t.Fatalf("%+v", err)
	}
	handler = server
	// A step outlives its request: none is left when the store closes.
	app.StopSteps = opts.Conversations.StopSteps
	t.Cleanup(app.StopSteps)

	return app
}

// PublishRules publishes affiliation rules.
func (a *App) PublishRules(rules ...model.AffiliationRule) {
	a.T.Helper()

	ctx := context.Background()
	if _, err := a.Store.SaveAffiliationDraft(ctx, rules, time.Now()); err != nil {
		a.T.Fatalf("%+v", err)
	}
	if _, err := a.Store.PublishAffiliationDraft(ctx, "test", time.Now()); err != nil {
		a.T.Fatalf("%+v", err)
	}
}

// PublishPolicy publishes a policy for a role, or for the instance when role
// is empty.
func (a *App) PublishPolicy(role string, doc model.PolicyDocument) {
	a.T.Helper()

	scope := model.ScopeRole
	if role == "" {
		scope = model.ScopeInstance
	}

	ctx := context.Background()
	if _, err := a.Store.SavePolicyDraft(ctx, scope, role, doc, time.Now()); err != nil {
		a.T.Fatalf("%+v", err)
	}
	if _, err := a.Store.PublishPolicyDraft(ctx, scope, role, "test", time.Now()); err != nil {
		a.T.Fatalf("%+v", err)
	}
}

// Client is a browser: a cookie jar and the CSRF token of its session.
type Client struct {
	T    *testing.T
	HTTP *http.Client
	Base string
	CSRF string
}

// NewClient returns a browser that is not signed in.
func (a *App) NewClient() *Client {
	jar, _ := cookiejar.New(nil)

	return &Client{T: a.T, HTTP: &http.Client{Jar: jar}, Base: a.Server.URL}
}

// TryLogin runs the sign-in flow as account and returns the page it lands
// on, without failing the test.
func (a *App) TryLogin(account Account) (*Client, *http.Response) {
	a.T.Helper()

	a.IdP.SignInAs(account)

	client := a.NewClient()

	res, err := client.HTTP.Get(a.Server.URL + "/auth/forge/start")
	if err != nil {
		a.T.Fatalf("%+v", err)
	}
	_, _ = io.Copy(io.Discard, res.Body)
	res.Body.Close()

	return client, res
}

// Login signs in as account and fails the test when access is refused.
func (a *App) Login(account Account) *Client {
	a.T.Helper()

	client, res := a.TryLogin(account)
	if res.Request.URL.Path == "/login" {
		a.T.Fatalf("sign-in refused for %s: landed on %s", account.Email, res.Request.URL)
	}

	var me struct {
		CSRFToken string `json:"csrf_token"`
	}
	if status := client.JSON(http.MethodGet, "/api/me", nil, &me); status != http.StatusOK {
		a.T.Fatalf("/api/me answered %d", status)
	}
	client.CSRF = me.CSRFToken

	return client
}

// Verified builds a verified account from an email.
func Verified(email string) Account {
	return Account{Subject: "sub-" + email, Email: email, EmailVerified: true, Name: email}
}

// Do sends a request with the session's CSRF token.
func (c *Client) Do(method, path string, contentType string, body io.Reader) *http.Response {
	c.T.Helper()

	req, err := http.NewRequest(method, c.Base+path, body)
	if err != nil {
		c.T.Fatalf("%+v", err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if c.CSRF != "" {
		req.Header.Set("X-CSRF-Token", c.CSRF)
	}

	res, err := c.HTTP.Do(req)
	if err != nil {
		c.T.Fatalf("%+v", err)
	}

	return res
}

// Raw sends a JSON request and returns the status and the raw body.
func (c *Client) Raw(method, path string, body any) (int, []byte) {
	c.T.Helper()

	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			c.T.Fatalf("%+v", err)
		}
		reader = bytes.NewReader(encoded)
	}

	res := c.Do(method, path, "application/json", reader)
	defer res.Body.Close()

	raw, err := io.ReadAll(res.Body)
	if err != nil {
		c.T.Fatalf("%+v", err)
	}

	return res.StatusCode, raw
}

// JSON sends a JSON request and decodes a JSON answer into out.
func (c *Client) JSON(method, path string, body any, out any) int {
	c.T.Helper()

	status, raw := c.Raw(method, path, body)
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			c.T.Fatalf("%s %s answered %d with a non-JSON body: %s", method, path, status, raw)
		}
	}

	return status
}

// Form posts a form, with the CSRF field pages expect.
func (c *Client) Form(path string, values url.Values) *http.Response {
	c.T.Helper()

	if values == nil {
		values = url.Values{}
	}
	values.Set("_csrf", c.CSRF)

	res := c.Do(http.MethodPost, path, "application/x-www-form-urlencoded", strings.NewReader(values.Encode()))
	_, _ = io.Copy(io.Discard, res.Body)
	res.Body.Close()

	return res
}

// Event is one server-sent event.
type Event struct {
	Name string
	Data json.RawMessage
}

// ParseSSE splits an event stream body into events.
func ParseSSE(raw []byte) []Event {
	var events []Event

	for _, block := range strings.Split(string(raw), "\n\n") {
		var event Event
		for _, line := range strings.Split(block, "\n") {
			if name, ok := strings.CutPrefix(line, "event: "); ok {
				event.Name = name
			}
			if data, ok := strings.CutPrefix(line, "data: "); ok {
				event.Data = json.RawMessage(data)
			}
		}
		if event.Name != "" {
			events = append(events, event)
		}
	}

	return events
}

// APIError is the error body of the API.
type APIError struct {
	Error struct {
		Code       string `json:"code"`
		Message    string `json:"message"`
		Reason     string `json:"reason"`
		Rule       string `json:"rule"`
		ProviderID string `json:"provider_id"`
	} `json:"error"`
}
