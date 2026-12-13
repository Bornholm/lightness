// Package llm connects the relay to LLM providers through genai.
package llm

import (
	"context"
	"net/url"
	"sync"
	"time"

	"github.com/bornholm/lightness/internal/adapter/oauthflow"
	"github.com/bornholm/lightness/internal/adapter/secret"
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
	// Flow runs the steps of the authorization code flow.
	Flow oauthflow.Flow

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

// audienceParams asks for a token meant for the LLM provider. "resource" is
// RFC 8707; "audience" is what several authorization servers read instead.
func audienceParams(audience string) map[string]string {
	if audience == "" {
		return nil
	}

	return map[string]string{"audience": audience, "resource": audience}
}

func (t *UserTokens) AuthURL(ctx context.Context, provider *model.LLMProvider, state, verifier, redirectURL string) (string, error) {
	if err := t.sealer().Available(ctx); err != nil {
		if errors.Is(err, port.ErrNoEncryptionKey) {
			return "", errors.New("no token encryption key is configured: user-token providers are unavailable")
		}

		return "", errors.WithStack(err)
	}

	conf, err := t.config(ctx, provider, redirectURL)
	if err != nil {
		return "", errors.WithStack(err)
	}

	return t.Flow.AuthCodeURL(conf, state, verifier, audienceParams(provider.OAuth.Audience), true), nil
}

func (t *UserTokens) Exchange(ctx context.Context, userID string, provider *model.LLMProvider, code, verifier, redirectURL string) error {
	conf, err := t.config(ctx, provider, redirectURL)
	if err != nil {
		return errors.WithStack(err)
	}

	token, err := t.Flow.Exchange(ctx, conf, code, verifier, audienceParams(provider.OAuth.Audience))
	if err != nil {
		return errors.WithStack(err)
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

	// A refusal of the refresh token is ErrReauthRequired: nothing the
	// relay can do alone, and no fallback credential exists.
	token, err := t.Flow.Refresh(ctx, conf, refresh)
	if err != nil {
		return "", errors.WithStack(err)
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

// sealer encrypts the tokens. Personal storage locations use the same key
// and the same mechanism for their secrets.
func (t *UserTokens) sealer() *secret.Sealer {
	return &secret.Sealer{Secrets: t.Secrets, KeyRef: t.KeyRef}
}

func (t *UserTokens) encrypt(ctx context.Context, plain string) ([]byte, error) {
	sealed, err := t.sealer().Seal(ctx, plain)

	return sealed, errors.WithStack(err)
}

func (t *UserTokens) decrypt(ctx context.Context, sealed []byte) (string, error) {
	plain, err := t.sealer().Open(ctx, sealed)

	return plain, errors.WithStack(err)
}

// sameOrigin reports whether two URLs share scheme and host.
func sameOrigin(a, b *url.URL) bool {
	return a.Scheme == b.Scheme && a.Host == b.Host
}

var _ port.UserTokens = &UserTokens{}
