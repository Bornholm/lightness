package model

import (
	"strings"
	"time"
)

// AuthMode tells how the relay authenticates to an LLM provider.
type AuthMode string

const (
	// AuthAPIKey uses an instance key, typed or read from a secret reference.
	AuthAPIKey AuthMode = "api_key"
	// AuthUserToken sends an access token the user obtained for this
	// provider. Never the identity token of the lightness session.
	AuthUserToken AuthMode = "user_token"
)

// OAuthClient describes how a user obtains an access token for a provider in
// user-token mode. It is a different OAuth2 client from the sign-in one, so
// the token carries the audience and scopes the provider expects.
type OAuthClient struct {
	// Issuer enables discovery. When empty, AuthURL and TokenURL are used.
	Issuer          string   `json:"issuer,omitempty"`
	AuthURL         string   `json:"auth_url,omitempty"`
	TokenURL        string   `json:"token_url,omitempty"`
	ClientID        string   `json:"client_id"`
	ClientSecretRef string   `json:"client_secret_ref,omitempty"`
	Audience        string   `json:"audience,omitempty"`
	Scopes          []string `json:"scopes,omitempty"`
}

// LLMProvider is an upstream the relay can call. It holds references to
// secrets, or the secrets sealed (see port.SealedRefPrefix), never in clear.
type LLMProvider struct {
	ID   string `gorm:"primaryKey"`
	Name string `gorm:"not null"`
	// Kind is a genai provider name: openai, anthropic, mistral...
	Kind      string      `gorm:"not null"`
	BaseURL   string      `gorm:"not null"`
	AuthMode  AuthMode    `gorm:"not null"`
	SecretRef string      // api_key mode
	OAuth     OAuthClient `gorm:"serializer:json"` // user_token mode
	Enabled   bool
	// DiscoverModels makes the provider list its own models: the relay
	// asks it, with the credential of the mode, instead of reading rows of
	// the catalog. In user-token mode each user gets their own list.
	DiscoverModels bool
	// DefaultContextWindow and DefaultMaxOutputTokens size a discovered
	// model whose provider does not say.
	DefaultContextWindow   int
	DefaultMaxOutputTokens int
	// DiscoveredVision says the discovered models accept images.
	DiscoveredVision bool
	// SessionHeader names the HTTP header some providers ask for, which
	// carries an identifier that stays the same along a conversation, for
	// their routing and their prompt cache. Empty sends none.
	SessionHeader string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// ValidSessionHeader reports whether name can be the session header of a
// provider: a header name, and none of those that carry the credential or
// shape the request.
func ValidSessionHeader(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}

	for _, r := range name {
		letter := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
		if digit := r >= '0' && r <= '9'; !letter && !digit && r != '-' && r != '_' {
			return false
		}
	}

	switch strings.ToLower(name) {
	case "authorization", "proxy-authorization", "cookie", "host", "content-type", "content-length", "accept", "user-agent", "x-api-key", "api-key":
		return false
	}

	return true
}

// LLMModel is a model exposed to users, on one provider.
type LLMModel struct {
	ID         string `gorm:"primaryKey"`
	ProviderID string `gorm:"index;not null"`
	// Name is what the provider calls the model.
	Name            string `gorm:"not null"`
	Label           string
	ContextWindow   int
	MaxOutputTokens int
	// Vision says the model accepts images: it is sent the screenshots
	// and pictures tools return.
	Vision    bool
	Enabled   bool
	CreatedAt time.Time
	UpdatedAt time.Time
}

// DiscoveredSeparator sits between the identifier of a provider and the
// name of one of its discovered models, to make the identifier of the model.
const DiscoveredSeparator = "/"

// DiscoveredAll, after the identifier of a provider and the separator,
// names in a policy every model the provider discovers.
const DiscoveredAll = "*"

// DiscoveredLink is the name of the entry a user picks to link their account
// to a discovering provider, before any model of theirs can be listed.
const DiscoveredLink = "@link"

// DiscoveredID is the identifier of a model a provider discovers.
func DiscoveredID(providerID, name string) string {
	return providerID + DiscoveredSeparator + name
}

// DiscoveredModel is a model as a provider lists it. A zero window means the
// provider did not give it.
type DiscoveredModel struct {
	Name            string
	Label           string
	ContextWindow   int
	MaxOutputTokens int
}

// CatalogEntry is a model as a user sees it in their effective catalog.
type CatalogEntry struct {
	ModelID      string   `json:"id"`
	Label        string   `json:"label"`
	ProviderID   string   `json:"provider_id"`
	ProviderName string   `json:"provider_name"`
	AuthMode     AuthMode `json:"auth_mode"`
	// Linked tells, in user-token mode, whether the user holds a token for
	// the provider.
	Linked        bool `json:"linked"`
	ContextWindow int  `json:"context_window"`
	// Discovered tells the provider listed the model itself.
	Discovered bool `json:"discovered,omitempty"`
	// Vision tells the model accepts images.
	Vision bool `json:"vision,omitempty"`
}

// UserProviderToken is the encrypted OAuth2 token a user holds for an LLM
// provider in user-token mode.
type UserProviderToken struct {
	UserID       string `gorm:"primaryKey"`
	ProviderID   string `gorm:"primaryKey"`
	AccessToken  []byte // encrypted
	RefreshToken []byte // encrypted
	Expiry       time.Time
	UpdatedAt    time.Time
}

// AuditEntry records a decision or an invocation. It never holds a token, a
// secret or business content.
type AuditEntry struct {
	ID            string `gorm:"primaryKey"`
	CorrelationID string `gorm:"index"`
	Actor         string `gorm:"index"`
	WorkspaceID   string `gorm:"index"`
	Action        string `gorm:"index;not null"`
	Target        string
	Decision      string
	Status        string
	StartedAt     time.Time `gorm:"index"`
	DurationMs    int64
}
