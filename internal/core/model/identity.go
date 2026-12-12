package model

import "time"

// RoleAdmin is the only built-in role. It gives access to the administration
// pages; every other role is defined by the administrator.
const RoleAdmin = "admin"

// Identity is what an identity provider asserts about the person who just
// signed in, normalised across protocols.
type Identity struct {
	// Issuer and Subject together are the permanent key of a user. The email
	// is not: it can change, and it only serves affiliation.
	Issuer        string
	Subject       string
	Email         string
	EmailVerified bool
	DisplayName   string
}

// User is a person known to this instance.
type User struct {
	ID          string `gorm:"primaryKey"`
	Issuer      string `gorm:"uniqueIndex:idx_users_identity;not null"`
	Subject     string `gorm:"uniqueIndex:idx_users_identity;not null"`
	Email       string `gorm:"index"`
	DisplayName string
	CreatedAt   time.Time
	LastLoginAt time.Time
}

// Session is an open browser session. Only a hash of the cookie value is
// stored, so a leaked database does not give sessions away.
type Session struct {
	TokenHash string `gorm:"primaryKey"`
	UserID    string `gorm:"index;not null"`
	CSRFToken string `gorm:"not null"`
	CreatedAt time.Time
	ExpiresAt time.Time `gorm:"index"`
}

// Role is a named set of people, to which policies are attached.
type Role struct {
	Name        string `gorm:"primaryKey"`
	Description string
	CreatedAt   time.Time
}

// SelectorKind tells how an affiliation rule matches an email address.
type SelectorKind string

const (
	// SelectorEmail matches one exact address.
	SelectorEmail SelectorKind = "email"
	// SelectorDomain matches one exact domain, not its subdomains.
	SelectorDomain SelectorKind = "domain"
)

// AffiliationRule maps an email selector to an activation decision.
type AffiliationRule struct {
	Kind  SelectorKind `json:"kind"`
	Value string       `json:"value"`
	// Enabled false is an explicit refusal: it stops the evaluation like any
	// other match.
	Enabled bool `json:"enabled"`
	// Role is only meaningful when Enabled is true.
	Role string `json:"role,omitempty"`
}

// RuleSetStatus is the lifecycle state of a versioned document.
type RuleSetStatus string

const (
	StatusDraft     RuleSetStatus = "draft"
	StatusPublished RuleSetStatus = "published"
)

// AffiliationRuleSet is one version of the ordered affiliation rules. At most
// one draft exists; the published version with the highest number applies.
type AffiliationRuleSet struct {
	Version     int               `gorm:"primaryKey;autoIncrement:false"`
	Status      RuleSetStatus     `gorm:"index;not null"`
	Rules       []AffiliationRule `gorm:"serializer:json"`
	UpdatedAt   time.Time
	PublishedAt *time.Time
	PublishedBy string
}

// Affiliation is the outcome of evaluating the rules for one identity.
type Affiliation struct {
	Allowed bool
	Role    string
	// RuleIndex is the 1-based position of the rule that decided, 0 when no
	// rule matched or the decision came from elsewhere.
	RuleIndex int
	// Reason is a stable code the interface translates.
	Reason AffiliationReason
	// RuleSetVersion is the published version that was evaluated.
	RuleSetVersion int
}

// AffiliationReason explains an affiliation decision.
type AffiliationReason string

const (
	ReasonRuleEnabled     AffiliationReason = "rule_enabled"
	ReasonRuleDisabled    AffiliationReason = "rule_disabled"
	ReasonNoMatch         AffiliationReason = "no_match"
	ReasonEmailUnverified AffiliationReason = "email_unverified"
	ReasonBootstrapAdmin  AffiliationReason = "bootstrap_admin"
)
