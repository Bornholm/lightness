package port

import (
	"context"
	"encoding/json"
	"errors"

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
	// DeleteMCPServer removes the server and its tools.
	DeleteMCPServer(ctx context.Context, id string) error

	// ListMCPTools lists the tools of a server, or of every server when
	// serverID is empty, by server then name.
	ListMCPTools(ctx context.Context, serverID string) ([]model.MCPTool, error)
	GetMCPTool(ctx context.Context, serverID, name string) (*model.MCPTool, error)
	SaveMCPTool(ctx context.Context, tool *model.MCPTool) error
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
