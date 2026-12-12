// Package identity implements sign-in with external providers.
package identity

import (
	"context"
	"sync"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/pkg/errors"
	"golang.org/x/oauth2"
)

// OIDCOptions configures a provider that supports OpenID Connect discovery:
// Gitea, GitLab, Google, Keycloak and the like.
type OIDCOptions struct {
	Name         string
	Label        string
	Issuer       string
	ClientID     string
	ClientSecret string
	Scopes       []string
}

// OIDC signs in with the authorization code flow, PKCE and a nonce.
//
// Discovery is lazy: an identity provider that is down when lightness starts
// must not prevent the server from starting, nor the other providers from
// working.
type OIDC struct {
	opts OIDCOptions

	mu       sync.Mutex
	provider *oidc.Provider
}

func NewOIDC(opts OIDCOptions) *OIDC {
	if len(opts.Scopes) == 0 {
		opts.Scopes = []string{oidc.ScopeOpenID, "profile", "email"}
	}

	return &OIDC{opts: opts}
}

func (p *OIDC) Name() string  { return p.opts.Name }
func (p *OIDC) Label() string { return p.opts.Label }

func (p *OIDC) discover(ctx context.Context) (*oidc.Provider, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.provider != nil {
		return p.provider, nil
	}

	provider, err := oidc.NewProvider(ctx, p.opts.Issuer)
	if err != nil {
		return nil, errors.Wrapf(err, "could not discover identity provider %q", p.opts.Name)
	}

	p.provider = provider

	return provider, nil
}

func (p *OIDC) config(provider *oidc.Provider, redirectURL string) *oauth2.Config {
	return &oauth2.Config{
		ClientID:     p.opts.ClientID,
		ClientSecret: p.opts.ClientSecret,
		Endpoint:     provider.Endpoint(),
		RedirectURL:  redirectURL,
		Scopes:       p.opts.Scopes,
	}
}

// AuthURL returns "" when discovery fails; the caller reports the provider
// as unavailable.
func (p *OIDC) AuthURL(state, nonce, verifier, redirectURL string) string {
	provider, err := p.discover(context.Background())
	if err != nil {
		return ""
	}

	return p.config(provider, redirectURL).AuthCodeURL(state,
		oidc.Nonce(nonce),
		oauth2.S256ChallengeOption(verifier),
	)
}

func (p *OIDC) Exchange(ctx context.Context, code, nonce, verifier, redirectURL string) (model.Identity, error) {
	provider, err := p.discover(ctx)
	if err != nil {
		return model.Identity{}, errors.WithStack(err)
	}

	token, err := p.config(provider, redirectURL).Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		return model.Identity{}, errors.Wrap(err, "could not exchange the authorization code")
	}

	rawIDToken, ok := token.Extra("id_token").(string)
	if !ok {
		return model.Identity{}, errors.New("the provider returned no id_token")
	}

	idToken, err := provider.Verifier(&oidc.Config{ClientID: p.opts.ClientID}).Verify(ctx, rawIDToken)
	if err != nil {
		return model.Identity{}, errors.Wrap(err, "could not verify the id_token")
	}

	if idToken.Nonce != nonce {
		return model.Identity{}, errors.New("the id_token nonce does not match")
	}

	var claims identityClaims
	if err := idToken.Claims(&claims); err != nil {
		return model.Identity{}, errors.WithStack(err)
	}

	// Some providers, Gitea among them depending on its version, only put
	// the email in the userinfo response.
	if claims.Email == "" || claims.EmailVerified == nil {
		info, err := provider.UserInfo(ctx, oauth2.StaticTokenSource(token))
		if err == nil {
			var extra identityClaims
			if err := info.Claims(&extra); err == nil {
				claims.merge(extra)
			}
		}
	}

	return model.Identity{
		// The issuer of the verified token, not the configured one: they
		// are equal after Verify, and this is the value that was signed.
		Issuer:        idToken.Issuer,
		Subject:       idToken.Subject,
		Email:         claims.Email,
		EmailVerified: claims.EmailVerified != nil && bool(*claims.EmailVerified),
		DisplayName:   claims.displayName(),
	}, nil
}

type identityClaims struct {
	Email             string    `json:"email"`
	EmailVerified     *flexBool `json:"email_verified"`
	Name              string    `json:"name"`
	PreferredUsername string    `json:"preferred_username"`
}

func (c *identityClaims) merge(other identityClaims) {
	if c.Email == "" {
		c.Email = other.Email
		// The verification flag describes the email it came with.
		c.EmailVerified = other.EmailVerified
	} else if c.EmailVerified == nil && other.Email == c.Email {
		c.EmailVerified = other.EmailVerified
	}
	if c.Name == "" {
		c.Name = other.Name
	}
	if c.PreferredUsername == "" {
		c.PreferredUsername = other.PreferredUsername
	}
}

func (c identityClaims) displayName() string {
	if c.Name != "" {
		return c.Name
	}
	if c.PreferredUsername != "" {
		return c.PreferredUsername
	}

	return c.Email
}

// flexBool accepts true and "true": some providers send email_verified as a
// string.
type flexBool bool

func (b *flexBool) UnmarshalJSON(data []byte) error {
	switch string(data) {
	case "true", `"true"`:
		*b = true
	default:
		*b = false
	}

	return nil
}

var _ port.IdentityProvider = &OIDC{}
