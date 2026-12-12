// Package testkit provides the fakes the tests run against: an OpenID
// Connect provider and an OpenAI-compatible LLM provider.
package testkit

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
)

// Account is a person the fake provider knows.
type Account struct {
	Subject       string
	Email         string
	EmailVerified bool
	Name          string
}

// IdP is an OpenID Connect provider and OAuth2 authorization server. Its
// authorization endpoint signs in Current without asking anything.
type IdP struct {
	Server *httptest.Server
	key    *rsa.PrivateKey

	mu sync.Mutex
	// Current is who the next authorization request signs in.
	Current Account
	// TokenTTL is the lifetime of the access tokens issued.
	TokenTTL time.Duration
	// FailRefresh makes the token endpoint refuse refresh tokens.
	FailRefresh bool
	// Audiences records the audience each authorization request asked for.
	Audiences []string

	codes   map[string]grant
	counter int
}

type grant struct {
	account   Account
	nonce     string
	challenge string
	clientID  string
	audience  string
}

// NewIdP starts a fake provider, stopped when the test ends.
func NewIdP(t *testing.T) *IdP {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}

	idp := &IdP{key: key, codes: map[string]grant{}, TokenTTL: time.Hour}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", idp.discovery)
	mux.HandleFunc("GET /keys", idp.keys)
	mux.HandleFunc("GET /authorize", idp.authorize)
	mux.HandleFunc("POST /token", idp.token)
	mux.HandleFunc("GET /userinfo", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unused", http.StatusNotFound)
	})

	idp.Server = httptest.NewServer(mux)
	t.Cleanup(idp.Server.Close)

	return idp
}

// Issuer is the issuer URL of the provider.
func (i *IdP) Issuer() string { return i.Server.URL }

// SignInAs sets who the next authorization request signs in.
func (i *IdP) SignInAs(account Account) {
	i.mu.Lock()
	defer i.mu.Unlock()

	i.Current = account
}

func (i *IdP) discovery(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, map[string]any{
		"issuer":                                i.Issuer(),
		"authorization_endpoint":                i.Issuer() + "/authorize",
		"token_endpoint":                        i.Issuer() + "/token",
		"jwks_uri":                              i.Issuer() + "/keys",
		"userinfo_endpoint":                     i.Issuer() + "/userinfo",
		"id_token_signing_alg_values_supported": []string{"RS256"},
	})
}

func (i *IdP) keys(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{
		{Key: &i.key.PublicKey, KeyID: "test", Algorithm: "RS256", Use: "sig"},
	}})
}

func (i *IdP) authorize(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()

	i.mu.Lock()
	i.counter++
	code := fmt.Sprintf("code-%d", i.counter)
	i.codes[code] = grant{
		account:   i.Current,
		nonce:     query.Get("nonce"),
		challenge: query.Get("code_challenge"),
		clientID:  query.Get("client_id"),
		audience:  query.Get("audience"),
	}
	i.Audiences = append(i.Audiences, query.Get("audience"))
	i.mu.Unlock()

	redirect, err := url.Parse(query.Get("redirect_uri"))
	if err != nil {
		http.Error(w, "bad redirect_uri", http.StatusBadRequest)

		return
	}

	values := redirect.Query()
	values.Set("code", code)
	values.Set("state", query.Get("state"))
	redirect.RawQuery = values.Encode()

	http.Redirect(w, r, redirect.String(), http.StatusFound)
}

func (i *IdP) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)

		return
	}

	i.mu.Lock()
	defer i.mu.Unlock()

	var g grant

	switch r.PostFormValue("grant_type") {
	case "authorization_code":
		found, ok := i.codes[r.PostFormValue("code")]
		if !ok {
			oauthError(w, "invalid_grant")

			return
		}
		delete(i.codes, r.PostFormValue("code"))

		sum := sha256.Sum256([]byte(r.PostFormValue("code_verifier")))
		if found.challenge != "" && base64.RawURLEncoding.EncodeToString(sum[:]) != found.challenge {
			oauthError(w, "invalid_grant")

			return
		}

		g = found
	case "refresh_token":
		if i.FailRefresh {
			oauthError(w, "invalid_grant")

			return
		}

		// The refresh token carries the audience it was issued for.
		_, audience, _ := strings.Cut(r.PostFormValue("refresh_token"), "|")
		g = grant{account: i.Current, audience: audience}
	default:
		oauthError(w, "unsupported_grant_type")

		return
	}

	i.counter++

	response := map[string]any{
		// The audience is readable in the token so a test can tell which
		// token reached which party.
		"access_token":  fmt.Sprintf("access-%d|aud=%s", i.counter, g.audience),
		"refresh_token": fmt.Sprintf("refresh-%d|%s", i.counter, g.audience),
		"token_type":    "Bearer",
		"expires_in":    int(i.TokenTTL.Seconds()),
	}

	if g.clientID != "" {
		idToken, err := i.sign(map[string]any{
			"iss":            i.Issuer(),
			"sub":            g.account.Subject,
			"aud":            g.clientID,
			"exp":            time.Now().Add(time.Hour).Unix(),
			"iat":            time.Now().Unix(),
			"nonce":          g.nonce,
			"email":          g.account.Email,
			"email_verified": g.account.EmailVerified,
			"name":           g.account.Name,
		})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)

			return
		}

		response["id_token"] = idToken
	}

	writeJSON(w, response)
}

func (i *IdP) sign(claims map[string]any) (string, error) {
	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.RS256, Key: i.key},
		(&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", "test"),
	)
	if err != nil {
		return "", err
	}

	payload, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}

	signed, err := signer.Sign(payload)
	if err != nil {
		return "", err
	}

	return signed.CompactSerialize()
}

func oauthError(w http.ResponseWriter, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
}

func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}
