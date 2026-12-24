// Package port declares what the core needs from the outside.
package port

import (
	"context"
	"errors"
	"time"

	"github.com/bornholm/genai/llm"
	"github.com/bornholm/lightness/internal/core/model"
)

var (
	// ErrNotFound is returned for a missing resource, and for a resource the
	// caller must not learn the existence of.
	ErrNotFound = errors.New("not found")
	// ErrConflict is returned when a write lost a race or broke a uniqueness
	// rule.
	ErrConflict = errors.New("conflict")
	// ErrInvalid is returned for input the core refuses.
	ErrInvalid = errors.New("invalid")
)

// IdentityStore persists users and their sessions.
type IdentityStore interface {
	// UpsertUser finds the user of an identity by issuer and subject, or
	// creates it, and refreshes the email, the display name and the date of
	// the last sign-in. A blocked user is returned as it is: a refused
	// sign-in changes nothing.
	UpsertUser(ctx context.Context, identity model.Identity, now time.Time) (*model.User, error)
	GetUser(ctx context.Context, id string) (*model.User, error)
	// ListUsers returns everyone who signed in at least once, the last
	// sign-in first.
	ListUsers(ctx context.Context) ([]model.User, error)
	// UserUsage returns the use of the workspaces, by owner. A user
	// without a workspace has no entry.
	UserUsage(ctx context.Context) (map[string]model.UserUsage, error)
	// TouchUser records that a user was seen at now.
	TouchUser(ctx context.Context, id string, now time.Time) error
	// SetUserBlocked blocks a user at the given time, in the name of by,
	// and closes their sessions. A nil time unblocks.
	SetUserBlocked(ctx context.Context, id string, at *time.Time, by string) (*model.User, error)

	CreateSession(ctx context.Context, session *model.Session) error
	GetSession(ctx context.Context, tokenHash string) (*model.Session, error)
	DeleteSession(ctx context.Context, tokenHash string) error
	DeleteExpiredSessions(ctx context.Context, now time.Time) error
}

// PolicyStore persists roles, affiliation rules and policies. Every
// versioned document follows the same lifecycle: one editable draft, then
// immutable published versions.
type PolicyStore interface {
	ListRoles(ctx context.Context) ([]model.Role, error)
	SaveRole(ctx context.Context, role *model.Role) error
	DeleteRole(ctx context.Context, name string) error

	// PublishedAffiliation returns the latest published rule set, or
	// ErrNotFound.
	PublishedAffiliation(ctx context.Context) (*model.AffiliationRuleSet, error)
	// DraftAffiliation returns the draft, or ErrNotFound.
	DraftAffiliation(ctx context.Context) (*model.AffiliationRuleSet, error)
	// SaveAffiliationDraft replaces the rules of the draft, creating it
	// with the next version number when there is none.
	SaveAffiliationDraft(ctx context.Context, rules []model.AffiliationRule, now time.Time) (*model.AffiliationRuleSet, error)
	// PublishAffiliationDraft makes the draft the applicable version.
	PublishAffiliationDraft(ctx context.Context, by string, now time.Time) (*model.AffiliationRuleSet, error)

	// PublishedPolicy returns the latest published policy of a scope, or
	// ErrNotFound. Role is ignored for the instance scope.
	PublishedPolicy(ctx context.Context, scope model.PolicyScope, role string) (*model.Policy, error)
	DraftPolicy(ctx context.Context, scope model.PolicyScope, role string) (*model.Policy, error)
	SavePolicyDraft(ctx context.Context, scope model.PolicyScope, role string, doc model.PolicyDocument, now time.Time) (*model.Policy, error)
	PublishPolicyDraft(ctx context.Context, scope model.PolicyScope, role string, by string, now time.Time) (*model.Policy, error)
	// DiscardPolicyDraft removes the draft of a scope, or returns
	// ErrNotFound.
	DiscardPolicyDraft(ctx context.Context, scope model.PolicyScope, role string) error
	// ListPolicyVersions returns every version of a scope, the latest first.
	ListPolicyVersions(ctx context.Context, scope model.PolicyScope, role string) ([]model.Policy, error)
	// ListPolicyDrafts returns the drafts of every scope.
	ListPolicyDrafts(ctx context.Context) ([]model.Policy, error)
}

// LLMStore persists the provider and model catalog, and user tokens.
type LLMStore interface {
	ListProviders(ctx context.Context) ([]model.LLMProvider, error)
	GetProvider(ctx context.Context, id string) (*model.LLMProvider, error)
	SaveProvider(ctx context.Context, provider *model.LLMProvider) error
	DeleteProvider(ctx context.Context, id string) error

	ListModels(ctx context.Context) ([]model.LLMModel, error)
	GetModel(ctx context.Context, id string) (*model.LLMModel, error)
	SaveModel(ctx context.Context, m *model.LLMModel) error
	DeleteModel(ctx context.Context, id string) error

	GetUserToken(ctx context.Context, userID, providerID string) (*model.UserProviderToken, error)
	SaveUserToken(ctx context.Context, token *model.UserProviderToken) error
	DeleteUserToken(ctx context.Context, userID, providerID string) error
	ListUserTokenProviders(ctx context.Context, userID string) ([]string, error)
}

// AuditStore appends to and reads the audit log.
type AuditStore interface {
	AppendAudit(ctx context.Context, entry *model.AuditEntry) error
	ListAudit(ctx context.Context, limit int) ([]model.AuditEntry, error)
	// QueryAudit returns the entries a query selects, the latest first.
	QueryAudit(ctx context.Context, query model.AuditQuery) ([]model.AuditEntry, error)
	// CountAudit counts the entries a query selects, its limit and cursor
	// left aside.
	CountAudit(ctx context.Context, query model.AuditQuery) (int64, error)
	// GetAudit returns one entry, or ErrNotFound.
	GetAudit(ctx context.Context, id string) (*model.AuditEntry, error)
	// AuditActions lists the distinct actions of the journal.
	AuditActions(ctx context.Context) ([]string, error)
}

// SecretResolver turns a secret reference into its value. References look
// like "env:NAME" or "file:/path".
type SecretResolver interface {
	Resolve(ctx context.Context, ref string) (string, error)
}

// SealedRefPrefix starts a reference that holds the secret itself, sealed with
// the instance key, in base64. The server writes it when an administrator types
// a secret: a form refuses one given as a reference.
const SealedRefPrefix = "sealed:"

var (
	// ErrNoEncryptionKey means the instance has no key to seal secrets
	// with: what needs one is unavailable.
	ErrNoEncryptionKey = errors.New("no encryption key is configured")
	// ErrUnsealFailed means a sealed secret cannot be opened, usually
	// because the key changed since it was sealed.
	ErrUnsealFailed = errors.New("a sealed secret cannot be opened")
)

// SecretSealer encrypts the secrets users type, so that the database only
// holds them sealed. The key comes from the instance configuration, never
// from the database.
type SecretSealer interface {
	// Available returns ErrNoEncryptionKey, or a configuration error, when
	// nothing can be sealed.
	Available(ctx context.Context) error
	Seal(ctx context.Context, plain string) ([]byte, error)
	// Open returns ErrUnsealFailed when the value does not open with the
	// current key.
	Open(ctx context.Context, sealed []byte) (string, error)
}

// IdentityProvider signs a person in with an external provider.
type IdentityProvider interface {
	// Name is the stable identifier used in URLs.
	Name() string
	// Label is shown on the sign-in button.
	Label() string
	// AuthURL returns where to send the browser. State, nonce and verifier
	// are generated by the caller and bound to the browser.
	AuthURL(state, nonce, verifier, redirectURL string) string
	// Exchange completes the flow and returns the asserted identity.
	Exchange(ctx context.Context, code, nonce, verifier, redirectURL string) (model.Identity, error)
}

// ErrReauthRequired means the user holds no usable token for a provider and
// must go through its authorization flow again.
var ErrReauthRequired = errors.New("reauthentication required")

// UserTokens obtains and keeps the access tokens users hold for LLM
// providers in user-token mode.
type UserTokens interface {
	// AuthURL returns where to send the browser to link the user's account.
	AuthURL(ctx context.Context, provider *model.LLMProvider, state, verifier, redirectURL string) (string, error)
	// Exchange completes the flow and stores the tokens.
	Exchange(ctx context.Context, userID string, provider *model.LLMProvider, code, verifier, redirectURL string) error
	// AccessToken returns a valid access token, refreshing it when needed.
	// It returns ErrReauthRequired when there is none and none can be had.
	AccessToken(ctx context.Context, userID string, provider *model.LLMProvider) (string, error)
}

// ErrDiscoveryRefused means the provider refused the credential when asked
// for its models.
var ErrDiscoveryRefused = errors.New("the provider refused to list its models")

// ModelDiscovery asks a provider for the models a credential may use.
type ModelDiscovery interface {
	Discover(ctx context.Context, provider *model.LLMProvider, credential string) ([]model.DiscoveredModel, error)
}

type conversationKey struct{}

// WithConversation names, in the context of a call to a provider, the
// conversation the call belongs to. id is opaque: it tells two conversations
// apart and says nothing of them.
func WithConversation(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, conversationKey{}, id)
}

// ConversationFrom returns what WithConversation set, or "".
func ConversationFrom(ctx context.Context) string {
	id, _ := ctx.Value(conversationKey{}).(string)

	return id
}

// LLMClientFactory builds a client for one provider, one model and one
// credential. The client names the conversation of ctx to a provider that
// asks for it.
type LLMClientFactory interface {
	Client(ctx context.Context, provider *model.LLMProvider, m *model.LLMModel, credential string) (llm.ChatCompletionStreamingClient, error)
}
