package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"slices"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/policy"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

// ErrUnauthenticated means there is no valid session.
var ErrUnauthenticated = errors.New("unauthenticated")

// AccessDeniedError means the person is known but the affiliation rules
// refuse them.
type AccessDeniedError struct {
	Affiliation model.Affiliation
}

func (e *AccessDeniedError) Error() string {
	return "access denied: " + string(e.Affiliation.Reason)
}

// Principal is the authenticated person behind a request, with the rights
// that apply right now.
type Principal struct {
	User        *model.User
	Role        string
	Affiliation model.Affiliation
	CSRFToken   string
	Policies    policy.Set
}

// IsAdmin reports whether the principal may use the administration.
func (p *Principal) IsAdmin() bool {
	return p.Role == model.RoleAdmin
}

// Access signs people in and resolves, on every request, what they may do.
type Access struct {
	Identities      port.IdentityStore
	Policies        port.PolicyStore
	BootstrapAdmins []string
	SessionTTL      time.Duration
	Now             func() time.Time
}

func (a *Access) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}

	return time.Now()
}

// Clock returns the current time of the service.
func (a *Access) Clock() time.Time {
	return a.now()
}

// Affiliate evaluates the published rules for an email. Bootstrap
// administrators are checked first: they exist to recover from a rule set
// that locks everybody out, so no rule may override them.
func (a *Access) Affiliate(ctx context.Context, email string, verified bool) (model.Affiliation, error) {
	if verified && slices.Contains(a.BootstrapAdmins, normalizeEmail(email)) {
		return model.Affiliation{Allowed: true, Role: model.RoleAdmin, Reason: model.ReasonBootstrapAdmin}, nil
	}

	set, err := a.Policies.PublishedAffiliation(ctx)
	if errors.Is(err, port.ErrNotFound) {
		if !verified {
			return model.Affiliation{Reason: model.ReasonEmailUnverified}, nil
		}

		return model.Affiliation{Reason: model.ReasonNoMatch}, nil
	}
	if err != nil {
		return model.Affiliation{}, errors.WithStack(err)
	}

	affiliation := EvaluateAffiliation(set.Rules, email, verified)
	affiliation.RuleSetVersion = set.Version

	return affiliation, nil
}

// SignIn opens a session for an identity a provider asserted. It returns the
// session token to put in the cookie. An identity the rules refuse gets an
// *AccessDeniedError and no session.
func (a *Access) SignIn(ctx context.Context, identity model.Identity) (string, error) {
	if identity.Issuer == "" || identity.Subject == "" {
		return "", errors.New("the identity has no issuer or subject")
	}

	affiliation, err := a.Affiliate(ctx, identity.Email, identity.EmailVerified)
	if err != nil {
		return "", errors.WithStack(err)
	}
	if !affiliation.Allowed {
		return "", errors.WithStack(&AccessDeniedError{Affiliation: affiliation})
	}

	now := a.now()

	user, err := a.Identities.UpsertUser(ctx, identity, now)
	if err != nil {
		return "", errors.WithStack(err)
	}

	token, err := randomToken()
	if err != nil {
		return "", errors.WithStack(err)
	}

	csrf, err := randomToken()
	if err != nil {
		return "", errors.WithStack(err)
	}

	session := &model.Session{
		TokenHash: hashToken(token),
		UserID:    user.ID,
		CSRFToken: csrf,
		CreatedAt: now,
		ExpiresAt: now.Add(a.SessionTTL),
	}
	if err := a.Identities.CreateSession(ctx, session); err != nil {
		return "", errors.WithStack(err)
	}

	return token, nil
}

// Authenticate resolves a session token into a principal. The affiliation
// and the policies are read again each time, so a published change applies
// to sessions that are already open.
func (a *Access) Authenticate(ctx context.Context, token string) (*Principal, error) {
	if token == "" {
		return nil, errors.WithStack(ErrUnauthenticated)
	}

	session, err := a.Identities.GetSession(ctx, hashToken(token))
	if errors.Is(err, port.ErrNotFound) {
		return nil, errors.WithStack(ErrUnauthenticated)
	}
	if err != nil {
		return nil, errors.WithStack(err)
	}

	if !session.ExpiresAt.After(a.now()) {
		_ = a.Identities.DeleteSession(ctx, session.TokenHash)

		return nil, errors.WithStack(ErrUnauthenticated)
	}

	principal, err := a.PrincipalFor(ctx, session.UserID)
	if err != nil {
		return nil, err
	}

	principal.CSRFToken = session.CSRFToken

	return principal, nil
}

// PrincipalFor resolves the rights a known user has right now, as
// Authenticate does for a session: the affiliation and the policies are
// read again. The principal has no CSRF token: it is for requests that
// carry no session, such as the preview of a workspace.
func (a *Access) PrincipalFor(ctx context.Context, userID string) (*Principal, error) {
	user, err := a.Identities.GetUser(ctx, userID)
	if errors.Is(err, port.ErrNotFound) {
		return nil, errors.WithStack(ErrUnauthenticated)
	}
	if err != nil {
		return nil, errors.WithStack(err)
	}

	// A session only exists for an email the provider verified at sign-in.
	affiliation, err := a.Affiliate(ctx, user.Email, true)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	if !affiliation.Allowed {
		return nil, errors.WithStack(&AccessDeniedError{Affiliation: affiliation})
	}

	set, err := a.PolicySet(ctx, affiliation.Role)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	return &Principal{
		User:        user,
		Role:        affiliation.Role,
		Affiliation: affiliation,
		Policies:    set,
	}, nil
}

// SignOut closes a session.
func (a *Access) SignOut(ctx context.Context, token string) error {
	if token == "" {
		return nil
	}

	return errors.WithStack(a.Identities.DeleteSession(ctx, hashToken(token)))
}

// PolicySet loads the published policies that apply to a role.
func (a *Access) PolicySet(ctx context.Context, role string) (policy.Set, error) {
	var set policy.Set

	instance, err := a.Policies.PublishedPolicy(ctx, model.ScopeInstance, "")
	if err != nil && !errors.Is(err, port.ErrNotFound) {
		return set, errors.WithStack(err)
	}
	if err == nil {
		set.Instance = instance
	}

	if role == "" {
		return set, nil
	}

	rolePolicy, err := a.Policies.PublishedPolicy(ctx, model.ScopeRole, role)
	if err != nil && !errors.Is(err, port.ErrNotFound) {
		return set, errors.WithStack(err)
	}
	if err == nil {
		set.Role = rolePolicy
	}

	return set, nil
}

func randomToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", errors.WithStack(err)
	}

	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// RandomToken returns 256 bits of randomness, URL-safe.
func RandomToken() (string, error) {
	return randomToken()
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))

	return hex.EncodeToString(sum[:])
}
