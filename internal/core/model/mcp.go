package model

import "time"

// MCPAuthMode is how lightness identifies itself to a remote MCP server.
type MCPAuthMode string

const (
	// MCPAuthNone sends nothing but the fixed headers, for a public or a
	// test server.
	MCPAuthNone MCPAuthMode = "none"
	// MCPAuthStatic sends fixed headers, with a secret the operator
	// provisions, shared by the whole instance.
	MCPAuthStatic MCPAuthMode = "static"
	// MCPAuthUserKey sends a key each user types for themselves, in the
	// headers the administrator writes with {{user.key}}.
	MCPAuthUserKey MCPAuthMode = "user_key"
	// MCPAuthOAuthUser sends the access token each user obtained for the
	// server through an OAuth2 authorization code flow.
	MCPAuthOAuthUser MCPAuthMode = "oauth_user"
	// MCPAuthAssertion is reserved for the signed assertion. It is not
	// implemented yet: a server cannot be saved with it.
	MCPAuthAssertion MCPAuthMode = "assertion"
)

// Personal tells whether each user brings their own credential.
func (m MCPAuthMode) Personal() bool {
	return m == MCPAuthUserKey || m == MCPAuthOAuthUser
}

// MCPHeader is a header sent with every request to an MCP server. Its value
// is a template: see service.RenderTemplate.
type MCPHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// MCPServer is a remote MCP server the administrator declared. Its tools
// join the server tools of the instance.
type MCPServer struct {
	// ID names the server. It prefixes the identifiers of its tools and
	// names its command in the shell.
	ID    string `gorm:"primaryKey"`
	Label string
	// URL is the endpoint of the Streamable HTTP transport.
	URL      string      `gorm:"not null"`
	Enabled  bool        `gorm:"not null"`
	AuthMode MCPAuthMode `gorm:"not null"`
	// SecretRef is a reference, env:NAME or file:/path, or the secret sealed
	// (see port.SealedRefPrefix), never in clear.
	SecretRef string
	Headers   []MCPHeader `gorm:"serializer:json"`
	// KeyHelp and KeyURL tell users of the user_key mode how to get their
	// key: a short text and an https address.
	KeyHelp string
	KeyURL  string
	// OAuth is the client of the oauth_user mode. Issuer and Audience are
	// not used: the endpoints are configured by hand, and the resource is
	// the URL of the server.
	OAuth     OAuthClient `gorm:"serializer:json"`
	CreatedAt time.Time
	UpdatedAt time.Time
	// RefreshedAt is the last time the tools were listed, and RefreshError
	// why the last listing failed.
	RefreshedAt  *time.Time
	RefreshError string
}

// MCPAnnotations are the hints an MCP server gives about a tool. They
// prefill the classification of its effect and never decide it.
type MCPAnnotations struct {
	ReadOnly    bool  `json:"read_only,omitempty"`
	Destructive *bool `json:"destructive,omitempty"`
	OpenWorld   *bool `json:"open_world,omitempty"`
}

// MCPToolDefinition is what an MCP server says of a tool: what its
// fingerprint covers.
type MCPToolDefinition struct {
	Description string `json:"description"`
	// Input is the JSON Schema of the arguments, as the server sent it.
	Input string `json:"input"`
}

// MCPTool is the snapshot of one tool of an MCP server, as the last listing
// gave it, with what the administrator decided about it.
type MCPTool struct {
	ServerID    string            `gorm:"primaryKey"`
	Name        string            `gorm:"primaryKey"`
	Definition  MCPToolDefinition `gorm:"serializer:json"`
	Annotations MCPAnnotations    `gorm:"serializer:json"`
	// Fingerprint is the SHA-256 of the name, the description and the input
	// schema.
	Fingerprint string `gorm:"not null"`
	// Approved is the definition the administrator approved. The tool is
	// usable only while it matches the current one.
	Approved            *MCPToolDefinition `gorm:"serializer:json"`
	ApprovedFingerprint string
	// Effect is read, transmit or modify_external. Empty means not
	// classified, which counts as modify_external.
	Effect string
	// Imposed binds arguments to templates: lightness sets them on every
	// call, and the model does not see them.
	Imposed map[string]string `gorm:"serializer:json"`
	// Listed is false when the last listing no longer had the tool.
	Listed    bool `gorm:"not null"`
	Invalid   string
	FirstSeen time.Time
	UpdatedAt time.Time
}

// Active tells whether the tool may be offered and called: listed, valid,
// and approved as it is now.
func (t MCPTool) Active() bool {
	return t.Listed && t.Invalid == "" && t.Approved != nil && t.ApprovedFingerprint == t.Fingerprint
}

// MCPCredential is what one user holds for one MCP server in a personal
// mode. Every secret is sealed with the instance key before it reaches the
// database.
type MCPCredential struct {
	UserID   string `gorm:"primaryKey"`
	ServerID string `gorm:"primaryKey;index"`
	// Mode is the mode of the server when the credential was given. A
	// credential of another mode is not used.
	Mode MCPAuthMode `gorm:"not null"`
	// Key is the key of the user_key mode, sealed.
	Key []byte
	// AccessToken and RefreshToken are the tokens of the oauth_user mode,
	// sealed. A zero Expiry means the server announced none.
	AccessToken  []byte
	RefreshToken []byte
	Expiry       time.Time
	// Scope lists what the server granted, separated by spaces, when it said.
	Scope     string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// GoogleDriveServer is the server of the credentials users hold for Google
// Drive, which is not an MCP server: the OAuth flow is the same. No declaration
// may take this identifier.
const GoogleDriveServer = "@google-drive"
