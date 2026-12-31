// Package oauthflow runs the OAuth2 authorization code flow with PKCE on
// behalf of a user: the LLM providers in user_token mode and the MCP servers
// in oauth_user mode share it.
package oauthflow

import (
	"context"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/pkg/errors"
	"golang.org/x/oauth2"

	"github.com/bornholm/lightness/internal/core/port"
)

// Flow holds the steps of the flow that do not depend on who stores the
// tokens.
type Flow struct {
	// HTTP is the client of the requests to the token endpoint. Nil is the
	// default client of oauth2.
	HTTP *http.Client
}

func (f Flow) context(ctx context.Context) context.Context {
	if f.HTTP == nil {
		return ctx
	}

	return context.WithValue(ctx, oauth2.HTTPClient, f.HTTP)
}

func params(values map[string]string) []oauth2.AuthCodeOption {
	options := make([]oauth2.AuthCodeOption, 0, len(values))
	for name, value := range values {
		options = append(options, oauth2.SetAuthURLParam(name, value))
	}

	return options
}

// AuthCodeURL is where to send the browser: the challenge is the S256 hash
// of the verifier, and extra holds the parameters the server needs besides,
// such as resource or audience.
func (f Flow) AuthCodeURL(conf *oauth2.Config, state, verifier string, extra map[string]string, offline bool) string {
	options := append(params(extra), oauth2.S256ChallengeOption(verifier))
	if offline {
		options = append(options, oauth2.AccessTypeOffline)
	}

	return conf.AuthCodeURL(state, options...)
}

// Exchange trades a code for tokens, with the verifier of the flow.
func (f Flow) Exchange(ctx context.Context, conf *oauth2.Config, code, verifier string, extra map[string]string) (*oauth2.Token, error) {
	options := append(params(extra), oauth2.VerifierOption(verifier))

	token, err := conf.Exchange(f.context(ctx), code, options...)
	if err != nil {
		return nil, errors.Wrap(err, "could not exchange the authorization code")
	}

	return token, nil
}

// refused tells whether the authorization server turned the refresh token
// down for good. A 429 or a 5xx is an outage: the token is still valid, and
// asking the user to link the account again would not help.
func refused(err *oauth2.RetrieveError) bool {
	if err.Response == nil {
		return false
	}

	switch err.Response.StatusCode {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden:
		return true
	default:
		return false
	}
}

// Refresh obtains a new access token with a refresh token. A refusal of the
// authorization server (400, 401 or 403) is port.ErrReauthRequired: nothing can be done
// without the user. A refresh token the answer leaves out is kept.
func (f Flow) Refresh(ctx context.Context, conf *oauth2.Config, refresh string) (*oauth2.Token, error) {
	// The expired access token is left out so the source has to refresh.
	token, err := conf.TokenSource(f.context(ctx), &oauth2.Token{RefreshToken: refresh}).Token()
	if err != nil {
		var retrieve *oauth2.RetrieveError
		if errors.As(err, &retrieve) && refused(retrieve) {
			return nil, errors.WithStack(port.ErrReauthRequired)
		}

		return nil, errors.Wrap(err, "could not refresh the access token")
	}

	if token.RefreshToken == "" {
		token.RefreshToken = refresh
	}

	return token, nil
}

// Revoker gives tokens back to an authorization server (RFC 7009). A refresh
// token goes with its access tokens.
func (f Flow) Revoker(endpoint string) func(ctx context.Context, token string) error {
	client := f.HTTP
	if client == nil {
		client = http.DefaultClient
	}

	return func(ctx context.Context, token string) error {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(url.Values{"token": {token}}.Encode()))
		if err != nil {
			return errors.WithStack(err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

		res, err := client.Do(req)
		if err != nil {
			return errors.WithStack(err)
		}
		defer res.Body.Close()

		if res.StatusCode >= 300 {
			return errors.Errorf("the revocation answered %d", res.StatusCode)
		}

		return nil
	}
}

// Client implements port.UserOAuth on endpoints configured by hand. The
// client secret is a reference, resolved at each request.
type Client struct {
	Flow    Flow
	Secrets port.SecretResolver
}

var _ port.UserOAuth = (*Client)(nil)

func (c *Client) config(ctx context.Context, request port.OAuthRequest) (*oauth2.Config, error) {
	conf := &oauth2.Config{
		ClientID:    request.ClientID,
		Endpoint:    oauth2.Endpoint{AuthURL: request.AuthURL, TokenURL: request.TokenURL},
		RedirectURL: request.RedirectURL,
		Scopes:      request.Scopes,
	}

	if request.ClientSecretRef == "" {
		// A public client: its identifier goes in the body.
		conf.Endpoint.AuthStyle = oauth2.AuthStyleInParams

		return conf, nil
	}

	secret, err := c.Secrets.Resolve(ctx, request.ClientSecretRef)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	conf.ClientSecret = secret

	return conf, nil
}

func resource(request port.OAuthRequest) map[string]string {
	if request.Resource == "" {
		return nil
	}

	return map[string]string{"resource": request.Resource}
}

func convert(token *oauth2.Token) *port.OAuthToken {
	out := &port.OAuthToken{AccessToken: token.AccessToken, RefreshToken: token.RefreshToken}
	out.Scope, _ = token.Extra("scope").(string)

	switch {
	case token.ExpiresIn > 0:
		out.Lifetime = time.Duration(token.ExpiresIn) * time.Second
	case !token.Expiry.IsZero():
		out.Lifetime = max(time.Until(token.Expiry), time.Nanosecond)
	}

	return out
}

// AuthURL implements port.UserOAuth.
func (c *Client) AuthURL(ctx context.Context, request port.OAuthRequest, state, verifier string) (string, error) {
	conf, err := c.config(ctx, request)
	if err != nil {
		return "", err
	}

	extra := map[string]string{}
	maps.Copy(extra, resource(request))
	maps.Copy(extra, request.Params)

	return c.Flow.AuthCodeURL(conf, state, verifier, extra, false), nil
}

// Exchange implements port.UserOAuth.
func (c *Client) Exchange(ctx context.Context, request port.OAuthRequest, code, verifier string) (*port.OAuthToken, error) {
	conf, err := c.config(ctx, request)
	if err != nil {
		return nil, err
	}

	token, err := c.Flow.Exchange(ctx, conf, code, verifier, resource(request))
	if err != nil {
		return nil, err
	}

	return convert(token), nil
}

// Refresh implements port.UserOAuth.
func (c *Client) Refresh(ctx context.Context, request port.OAuthRequest, refresh string) (*port.OAuthToken, error) {
	conf, err := c.config(ctx, request)
	if err != nil {
		return nil, err
	}

	token, err := c.Flow.Refresh(ctx, conf, refresh)
	if err != nil {
		return nil, err
	}

	return convert(token), nil
}
