package identity

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
	"golang.org/x/oauth2"
)

// GitHubIssuer identifies github.com accounts. GitHub signs no id_token, so
// the issuer is a constant chosen here.
const GitHubIssuer = "https://github.com"

// GitHubOptions configures sign-in with GitHub, which speaks OAuth2 but not
// OpenID Connect.
type GitHubOptions struct {
	Name         string
	Label        string
	ClientID     string
	ClientSecret string
	// AuthURL, TokenURL and APIURL default to github.com. Tests and GitHub
	// Enterprise override them.
	AuthURL  string
	TokenURL string
	APIURL   string
}

type GitHub struct {
	opts GitHubOptions
}

func NewGitHub(opts GitHubOptions) *GitHub {
	if opts.AuthURL == "" {
		opts.AuthURL = "https://github.com/login/oauth/authorize"
	}
	if opts.TokenURL == "" {
		opts.TokenURL = "https://github.com/login/oauth/access_token"
	}
	if opts.APIURL == "" {
		opts.APIURL = "https://api.github.com"
	}

	return &GitHub{opts: opts}
}

func (p *GitHub) Name() string  { return p.opts.Name }
func (p *GitHub) Label() string { return p.opts.Label }

func (p *GitHub) config(redirectURL string) *oauth2.Config {
	return &oauth2.Config{
		ClientID:     p.opts.ClientID,
		ClientSecret: p.opts.ClientSecret,
		Endpoint:     oauth2.Endpoint{AuthURL: p.opts.AuthURL, TokenURL: p.opts.TokenURL},
		RedirectURL:  redirectURL,
		Scopes:       []string{"read:user", "user:email"},
	}
}

func (p *GitHub) AuthURL(state, _, verifier, redirectURL string) string {
	return p.config(redirectURL).AuthCodeURL(state, oauth2.S256ChallengeOption(verifier))
}

func (p *GitHub) Exchange(ctx context.Context, code, _, verifier, redirectURL string) (model.Identity, error) {
	conf := p.config(redirectURL)

	token, err := conf.Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		return model.Identity{}, errors.Wrap(err, "could not exchange the authorization code")
	}

	client := conf.Client(ctx, token)

	var user struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
		Name  string `json:"name"`
	}
	if err := p.get(ctx, client, "/user", &user); err != nil {
		return model.Identity{}, errors.WithStack(err)
	}
	if user.ID == 0 {
		return model.Identity{}, errors.New("github returned no account id")
	}

	var emails []struct {
		Email    string `json:"email"`
		Primary  bool   `json:"primary"`
		Verified bool   `json:"verified"`
	}
	if err := p.get(ctx, client, "/user/emails", &emails); err != nil {
		return model.Identity{}, errors.WithStack(err)
	}

	identity := model.Identity{
		Issuer: GitHubIssuer,
		// The numeric id never changes; the login can.
		Subject:     strconv.FormatInt(user.ID, 10),
		DisplayName: user.Name,
	}
	if identity.DisplayName == "" {
		identity.DisplayName = user.Login
	}

	// Only the primary address counts: a secondary verified address on a
	// company domain must not open that domain's affiliation.
	for _, email := range emails {
		if email.Primary {
			identity.Email = email.Email
			identity.EmailVerified = email.Verified
			break
		}
	}

	return identity, nil
}

func (p *GitHub) get(ctx context.Context, client *http.Client, path string, into any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.opts.APIURL+path, nil)
	if err != nil {
		return errors.WithStack(err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")

	res, err := client.Do(req)
	if err != nil {
		return errors.WithStack(err)
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		return errors.New(fmt.Sprintf("github answered %d on %s", res.StatusCode, path))
	}

	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return errors.WithStack(err)
	}

	return errors.WithStack(json.Unmarshal(body, into))
}

var _ port.IdentityProvider = &GitHub{}
