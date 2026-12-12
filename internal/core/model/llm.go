package model

import "time"

// AuthMode tells how the relay authenticates to an LLM provider.
type AuthMode string

const (
	// AuthAPIKey uses an instance key, read from a secret reference.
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
// secrets, never the secrets.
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
	CreatedAt time.Time
	UpdatedAt time.Time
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
	Enabled         bool
	CreatedAt       time.Time
	UpdatedAt       time.Time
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
