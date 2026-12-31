package testkit

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// AuthServer is an OAuth2 authorization server for a resource server, as an
// MCP server in oauth_user mode has: it insists on PKCE with S256 and on the
// resource parameter of RFC 8707, and rotates its refresh tokens. Its
// authorization endpoint grants Account without asking anything.
type AuthServer struct {
	*httptest.Server

	// ClientID is the only client it knows, public.
	ClientID string
	// Resource is the only resource it issues tokens for.
	Resource string

	mu sync.Mutex
	// Account is who the next authorization grants a token to.
	account string
	// ttl is the lifetime of the access tokens.
	ttl time.Duration
	// failRefresh refuses every refresh token, noRefresh issues none.
	// outage answers every token request with a 503.
	outage      bool
	failRefresh bool
	noRefresh   bool
	// scope is what the answers say was granted, nothing when empty.
	scope string

	codes     map[string]authGrant
	access    map[string]string // token to account
	refresh   map[string]string // token to account
	counter   int
	requests  []url.Values
	exchanges int
	refreshes int
}

type authGrant struct {
	account   string
	challenge string
	redirect  string
	resource  string
}

// NewAuthServer starts the fake server, for a client and a resource.
func NewAuthServer(t *testing.T, clientID, resource string) *AuthServer {
	t.Helper()

	a := &AuthServer{
		ClientID: clientID, Resource: resource, ttl: time.Hour,
		codes: map[string]authGrant{}, access: map[string]string{}, refresh: map[string]string{},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /authorize", a.authorize)
	mux.HandleFunc("POST /token", a.token)

	a.Server = httptest.NewServer(mux)
	t.Cleanup(a.Close)

	return a
}

// AuthURL and TokenURL are the endpoints to configure.
func (a *AuthServer) AuthURL() string  { return a.URL + "/authorize" }
func (a *AuthServer) TokenURL() string { return a.URL + "/token" }

// Grant sets who the next authorization is for.
func (a *AuthServer) Grant(account string) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.account = account
}

// FailRefresh makes the server refuse the refresh tokens, NoRefresh issue
// none.
func (a *AuthServer) FailRefresh(fail bool) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.failRefresh = fail
}

// Outage makes the token endpoint answer 503, as a server that is down
// for a moment would.
func (a *AuthServer) Outage(down bool) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.outage = down
}

func (a *AuthServer) NoRefresh(none bool) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.noRefresh = none
}

// Scope makes the answers say what was granted, whatever was asked.
func (a *AuthServer) Scope(scope string) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.scope = scope
}

// Requests returns the query of every authorization request.
func (a *AuthServer) Requests() []url.Values {
	a.mu.Lock()
	defer a.mu.Unlock()

	return append([]url.Values(nil), a.requests...)
}

// Exchanges and Refreshes count the token requests that succeeded.
func (a *AuthServer) Exchanges() int {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.exchanges
}

func (a *AuthServer) Refreshes() int {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.refreshes
}

// Holder returns the account an access token was issued to, if any.
func (a *AuthServer) Holder(token string) (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()

	account, ok := a.access[token]

	return account, ok
}

// Bearer accepts a request whose bearer token the server issued.
func (a *AuthServer) Bearer(header http.Header) bool {
	token, ok := strings.CutPrefix(header.Get("Authorization"), "Bearer ")
	if !ok {
		return false
	}

	_, known := a.Holder(token)

	return known
}

func (a *AuthServer) authorize(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()

	a.mu.Lock()
	a.requests = append(a.requests, query)
	a.mu.Unlock()

	switch {
	case query.Get("response_type") != "code", query.Get("client_id") != a.ClientID:
		http.Error(w, "unknown client", http.StatusBadRequest)

		return
	case query.Get("code_challenge_method") != "S256" || query.Get("code_challenge") == "":
		http.Error(w, "PKCE with S256 is required", http.StatusBadRequest)

		return
	case query.Get("resource") != a.Resource:
		http.Error(w, "unknown resource", http.StatusBadRequest)

		return
	}

	redirect, err := url.Parse(query.Get("redirect_uri"))
	if err != nil || redirect.Host == "" {
		http.Error(w, "bad redirect_uri", http.StatusBadRequest)

		return
	}

	a.mu.Lock()
	a.counter++
	code := fmt.Sprintf("code-%d", a.counter)
	a.codes[code] = authGrant{account: a.account, challenge: query.Get("code_challenge"), redirect: redirect.String(), resource: query.Get("resource")}
	a.mu.Unlock()

	values := redirect.Query()
	values.Set("code", code)
	values.Set("state", query.Get("state"))
	redirect.RawQuery = values.Encode()

	http.Redirect(w, r, redirect.String(), http.StatusFound)
}

func (a *AuthServer) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)

		return
	}

	client := r.PostFormValue("client_id")
	if user, _, ok := r.BasicAuth(); ok {
		client = user
	}

	if client != a.ClientID {
		oauthError(w, "invalid_client")

		return
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	if a.outage {
		http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)

		return
	}

	var account string

	switch r.PostFormValue("grant_type") {
	case "authorization_code":
		grant, ok := a.codes[r.PostFormValue("code")]
		delete(a.codes, r.PostFormValue("code"))

		sum := sha256.Sum256([]byte(r.PostFormValue("code_verifier")))

		switch {
		case !ok, base64.RawURLEncoding.EncodeToString(sum[:]) != grant.challenge,
			r.PostFormValue("redirect_uri") != grant.redirect, r.PostFormValue("resource") != grant.resource:
			oauthError(w, "invalid_grant")

			return
		}

		account = grant.account
		a.exchanges++
	case "refresh_token":
		known, ok := a.refresh[r.PostFormValue("refresh_token")]
		if a.failRefresh || !ok {
			oauthError(w, "invalid_grant")

			return
		}

		// A refresh token is good once.
		delete(a.refresh, r.PostFormValue("refresh_token"))

		account = known
		a.refreshes++
	default:
		oauthError(w, "unsupported_grant_type")

		return
	}

	a.counter++

	response := map[string]any{
		"access_token": fmt.Sprintf("at-%d-%s", a.counter, account),
		"token_type":   "Bearer",
		"expires_in":   int(a.ttl.Seconds()),
	}
	a.access[response["access_token"].(string)] = account
	if a.scope != "" {
		response["scope"] = a.scope
	}

	if !a.noRefresh {
		refresh := fmt.Sprintf("rt-%d-%s", a.counter, account)
		a.refresh[refresh] = account
		response["refresh_token"] = refresh
	}

	writeJSON(w, response)
}
