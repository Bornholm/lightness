package port

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
)

// MCPStore persists the MCP servers the administrator declared and the
// snapshots of their tools.
type MCPStore interface {
	ListMCPServers(ctx context.Context) ([]model.MCPServer, error)
	GetMCPServer(ctx context.Context, id string) (*model.MCPServer, error)
	// CreateMCPServer fails with ErrConflict when the identifier is taken.
	CreateMCPServer(ctx context.Context, server *model.MCPServer) error
	SaveMCPServer(ctx context.Context, server *model.MCPServer) error
	// DeleteMCPServer removes the server, its tools and the credentials
	// users hold for it.
	DeleteMCPServer(ctx context.Context, id string) error

	// ListMCPTools lists the tools of a server, or of every server when
	// serverID is empty, by server then name.
	ListMCPTools(ctx context.Context, serverID string) ([]model.MCPTool, error)
	GetMCPTool(ctx context.Context, serverID, name string) (*model.MCPTool, error)
	SaveMCPTool(ctx context.Context, tool *model.MCPTool) error

	// GetMCPCredential returns ErrNotFound when the user holds none.
	GetMCPCredential(ctx context.Context, userID, serverID string) (*model.MCPCredential, error)
	ListMCPCredentials(ctx context.Context, userID string) ([]model.MCPCredential, error)
	SaveMCPCredential(ctx context.Context, credential *model.MCPCredential) error
	// DeleteMCPCredential removes the credential of one user, or of every
	// user when userID is empty. Removing nothing is not an error.
	DeleteMCPCredential(ctx context.Context, userID, serverID string) error
}

// OAuthRequest is an OAuth2 client of a user flow, with its secret still a
// reference.
type OAuthRequest struct {
	AuthURL         string
	TokenURL        string
	ClientID        string
	ClientSecretRef string
	Scopes          []string
	RedirectURL     string
	// Resource is sent as the resource parameter of RFC 8707.
	Resource string
	// Params are what the authorization endpoint of this server needs
	// besides.
	Params map[string]string
}

// OAuthToken is what a token endpoint answered.
type OAuthToken struct {
	AccessToken  string
	RefreshToken string
	// Lifetime is how long the access token lasts from now, zero when the
	// server announced none. The caller dates it with its own clock.
	Lifetime time.Duration
	// Scope lists what was granted, separated by spaces. Empty, the server
	// did not say.
	Scope string
}

// UserOAuth runs the OAuth2 authorization code flow with PKCE (S256) for a
// user, against endpoints configured by hand.
type UserOAuth interface {
	// AuthURL returns where to send the browser.
	AuthURL(ctx context.Context, client OAuthRequest, state, verifier string) (string, error)
	// Exchange trades the code for tokens.
	Exchange(ctx context.Context, client OAuthRequest, code, verifier string) (*OAuthToken, error)
	// Refresh obtains a new access token. It returns ErrReauthRequired when
	// the authorization server refuses the refresh token.
	Refresh(ctx context.Context, client OAuthRequest, refreshToken string) (*OAuthToken, error)
}

// MCPEndpoint is where and how to reach an MCP server for one request. The
// headers are rendered: they may hold a secret, and must never be logged.
type MCPEndpoint struct {
	URL     string
	Headers map[string]string
}

// MCPToolDescription is a tool as tools/list describes it.
type MCPToolDescription struct {
	Name        string
	Description string
	// Input is the JSON Schema of the arguments.
	Input       json.RawMessage
	Annotations model.MCPAnnotations
}

// MCPContent is one block of the content of a tool result.
type MCPContent struct {
	// Type is text, image, audio, resource or resource_link.
	Type     string
	Text     string
	Data     []byte
	MIMEType string
	// URI and Name locate a resource.
	URI  string
	Name string
}

// MCPCallResult is what tools/call returned.
type MCPCallResult struct {
	Content    []MCPContent
	Structured json.RawMessage
	IsError    bool
}

// MCPFailureKind says how a request to an MCP server failed.
type MCPFailureKind string

const (
	// MCPUnreachable means the tool was not called: the connection or the
	// handshake failed, or the guard refused the address.
	MCPUnreachable MCPFailureKind = "unreachable"
	// MCPTooLarge means the answer went past the size budget.
	MCPTooLarge MCPFailureKind = "too_large"
	// MCPTimeout means the answer did not come within the time budget.
	MCPTimeout MCPFailureKind = "timeout"
	// MCPCancelled means the caller gave up.
	MCPCancelled MCPFailureKind = "cancelled"
	// MCPProtocol means the request was sent and the answer is unusable.
	MCPProtocol MCPFailureKind = "protocol"
	// MCPUnauthorized means the server answered 401 or 403: it refused the
	// credentials. The tool was not run.
	MCPUnauthorized MCPFailureKind = "unauthorized"
)

// ErrMCP is the kind every MCPError wraps.
var ErrMCP = errors.New("mcp request failed")

// MCPError is the failure of a request to an MCP server. Its message never
// holds the headers of the request.
type MCPError struct {
	Kind MCPFailureKind
	// Detail says what went wrong, for the administrator and the logs.
	Detail string
}

func (e *MCPError) Error() string {
	if e.Detail == "" {
		return "mcp: " + string(e.Kind)
	}

	return "mcp: " + string(e.Kind) + ": " + e.Detail
}

func (e *MCPError) Unwrap() error { return ErrMCP }

// MCPClient speaks to MCP servers over Streamable HTTP: tools/list and
// tools/call, nothing else.
type MCPClient interface {
	ListTools(ctx context.Context, endpoint MCPEndpoint) ([]MCPToolDescription, error)
	CallTool(ctx context.Context, endpoint MCPEndpoint, name string, arguments json.RawMessage) (*MCPCallResult, error)
}
