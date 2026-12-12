// Package llm connects the relay to LLM providers through genai.
package llm

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"sync"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/pkg/errors"
	"golang.org/x/oauth2"
)

// UserTokens implements port.UserTokens with the OAuth2 authorization code
// flow. Tokens are encrypted before they reach the database.
type UserTokens struct {
	Store   port.LLMStore
	Secrets port.SecretResolver
	// KeyRef is a secret reference to a 32-byte key, hex encoded.
	KeyRef string
	Now    func() time.Time

	mu        sync.Mutex
	endpoints map[string]oauth2.Endpoint // by issuer
}

func (t *UserTokens) now() time.Time {
	if t.Now != nil {
		return t.Now()
	}

	return time.Now()
}

func (t *UserTokens) config(ctx context.Context, provider *model.LLMProvider, redirectURL string) (*oauth2.Config, error) {
	client := provider.OAuth
	if client.ClientID == "" {
		return nil, errors.Errorf("provider %q has no OAuth2 client", provider.Name)
	}

	endpoint := oauth2.Endpoint{AuthURL: client.AuthURL, TokenURL: client.TokenURL}

	if client.Issuer != "" {
		discovered, err := t.discover(ctx, client.Issuer)
		if err != nil {
			return nil, errors.WithStack(err)
		}
		endpoint = discovered
	}

	if endpoint.AuthURL == "" || endpoint.TokenURL == "" {
		return nil, errors.Errorf("provider %q has no authorization endpoints", provider.Name)
	}

	var secret string
	if client.ClientSecretRef != "" {
		value, err := t.Secrets.Resolve(ctx, client.ClientSecretRef)
		if err != nil {
			return nil, errors.WithStack(err)
		}
		secret = value
	}

	return &oauth2.Config{
		ClientID:     client.ClientID,
		ClientSecret: secret,
		Endpoint:     endpoint,
		RedirectURL:  redirectURL,
		Scopes:       client.Scopes,
	}, nil
}

func (t *UserTokens) discover(ctx context.Context, issuer string) (oauth2.Endpoint, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if endpoint, ok := t.endpoints[issuer]; ok {
		return endpoint, nil
	}

	provider, err := oidc.NewProvider(ctx, issuer)
	if err != nil {
		return oauth2.Endpoint{}, errors.Wrap(err, "could not discover the authorization server")
	}

	if t.endpoints == nil {
		t.endpoints = map[string]oauth2.Endpoint{}
	}
	t.endpoints[issuer] = provider.Endpoint()

	return provider.Endpoint(), nil
}

// audienceOptions asks for a token meant for the LLM provider. "resource" is
// RFC 8707; "audience" is what several authorization servers read instead.
func audienceOptions(audience string) []oauth2.AuthCodeOption {
	if audience == "" {
		return nil
	}

	return []oauth2.AuthCodeOption{
		oauth2.SetAuthURLParam("audience", audience),
		oauth2.SetAuthURLParam("resource", audience),
	}
}

func (t *UserTokens) AuthURL(ctx context.Context, provider *model.LLMProvider, state, verifier, redirectURL string) (string, error) {
	if _, err := t.key(ctx); err != nil {
		return "", errors.WithStack(err)
	}

	conf, err := t.config(ctx, provider, redirectURL)
	if err != nil {
		return "", errors.WithStack(err)
	}

	opts := append(audienceOptions(provider.OAuth.Audience), oauth2.S256ChallengeOption(verifier), oauth2.AccessTypeOffline)

	return conf.AuthCodeURL(state, opts...), nil
}

func (t *UserTokens) Exchange(ctx context.Context, userID string, provider *model.LLMProvider, code, verifier, redirectURL string) error {
	conf, err := t.config(ctx, provider, redirectURL)
	if err != nil {
		return errors.WithStack(err)
	}

	opts := append(audienceOptions(provider.OAuth.Audience), oauth2.VerifierOption(verifier))

	token, err := conf.Exchange(ctx, code, opts...)
	if err != nil {
		return errors.Wrap(err, "could not exchange the authorization code")
	}

	return errors.WithStack(t.save(ctx, userID, provider.ID, token))
}

func (t *UserTokens) AccessToken(ctx context.Context, userID string, provider *model.LLMProvider) (string, error) {
	stored, err := t.Store.GetUserToken(ctx, userID, provider.ID)
	if errors.Is(err, port.ErrNotFound) {
		return "", errors.WithStack(port.ErrReauthRequired)
	}
	if err != nil {
		return "", errors.WithStack(err)
	}

	access, err := t.decrypt(ctx, stored.AccessToken)
	if err != nil {
		// A key rotation makes old tokens unreadable. Linking again fixes it.
		return "", errors.WithStack(port.ErrReauthRequired)
	}

	// A zero expiry means the provider announced none.
	if stored.Expiry.IsZero() || stored.Expiry.After(t.now().Add(30*time.Second)) {
		return access, nil
	}

	refresh, err := t.decrypt(ctx, stored.RefreshToken)
	if err != nil || refresh == "" {
		return "", errors.WithStack(port.ErrReauthRequired)
	}

	conf, err := t.config(ctx, provider, "")
	if err != nil {
		return "", errors.WithStack(err)
	}

	// The expired access token is left out so the source has to refresh.
	token, err := conf.TokenSource(ctx, &oauth2.Token{RefreshToken: refresh}).Token()
	if err != nil {
		var retrieve *oauth2.RetrieveError
		if errors.As(err, &retrieve) {
			// The authorization server refused the refresh token. Nothing
			// the relay can do alone, and no fallback credential exists.
			return "", errors.WithStack(port.ErrReauthRequired)
		}

		return "", errors.Wrap(err, "could not refresh the access token")
	}

	if token.RefreshToken == "" {
		token.RefreshToken = refresh
	}

	if err := t.save(ctx, userID, provider.ID, token); err != nil {
		return "", errors.WithStack(err)
	}

	return token.AccessToken, nil
}

func (t *UserTokens) save(ctx context.Context, userID, providerID string, token *oauth2.Token) error {
	access, err := t.encrypt(ctx, token.AccessToken)
	if err != nil {
		return errors.WithStack(err)
	}

	refresh, err := t.encrypt(ctx, token.RefreshToken)
	if err != nil {
		return errors.WithStack(err)
	}

	return errors.WithStack(t.Store.SaveUserToken(ctx, &model.UserProviderToken{
		UserID:       userID,
		ProviderID:   providerID,
		AccessToken:  access,
		RefreshToken: refresh,
		Expiry:       token.Expiry,
		UpdatedAt:    t.now(),
	}))
}

func (t *UserTokens) key(ctx context.Context) ([]byte, error) {
	if t.KeyRef == "" {
		return nil, errors.New("no token encryption key is configured: user-token providers are unavailable")
	}

	value, err := t.Secrets.Resolve(ctx, t.KeyRef)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	key, err := hex.DecodeString(value)
	if err != nil || len(key) != 32 {
		return nil, errors.New("the token encryption key must be 32 bytes, hex encoded")
	}

	return key, nil
}

func (t *UserTokens) gcm(ctx context.Context) (cipher.AEAD, error) {
	key, err := t.key(ctx)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	aead, err := cipher.NewGCM(block)

	return aead, errors.WithStack(err)
}

func (t *UserTokens) encrypt(ctx context.Context, plain string) ([]byte, error) {
	if plain == "" {
		return nil, nil
	}

	aead, err := t.gcm(ctx)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, errors.WithStack(err)
	}

	return aead.Seal(nonce, nonce, []byte(plain), nil), nil
}

func (t *UserTokens) decrypt(ctx context.Context, sealed []byte) (string, error) {
	if len(sealed) == 0 {
		return "", nil
	}

	aead, err := t.gcm(ctx)
	if err != nil {
		return "", errors.WithStack(err)
	}

	if len(sealed) < aead.NonceSize() {
		return "", errors.New("the stored token is truncated")
	}

	plain, err := aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], nil)
	if err != nil {
		return "", errors.WithStack(err)
	}

	return string(plain), nil
}

// sameOrigin reports whether two URLs share scheme and host.
func sameOrigin(a, b *url.URL) bool {
	return a.Scheme == b.Scheme && a.Host == b.Host
}

var _ port.UserTokens = &UserTokens{}
