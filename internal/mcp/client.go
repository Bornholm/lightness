// Package mcp is the client of the remote MCP servers. It speaks Streamable
// HTTP through the official SDK and uses tools/list and tools/call only. It
// opens no standing SSE stream and keeps no session from one request to the
// next: every operation connects, asks and closes.
package mcp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sync"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/pkg/errors"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
)

// DefaultMaxBytes is the size budget of the answers of one operation, the
// default budget of a plugin tool.
const DefaultMaxBytes = 8 << 20

// maxTools bounds what a listing keeps.
const maxTools = 500

// Client implements port.MCPClient.
type Client struct {
	// HTTP is the client every request goes through. In production it is
	// the one of the network guard: it checks the address it connects to
	// and follows no redirect to another origin.
	HTTP *http.Client
	// MaxBytes bounds the bodies of the answers of one operation. Zero is
	// DefaultMaxBytes.
	MaxBytes int64
	// Version is sent as the version of the client.
	Version string
}

var _ port.MCPClient = (*Client)(nil)

func (c *Client) maxBytes() int64 {
	if c.MaxBytes > 0 {
		return c.MaxBytes
	}

	return DefaultMaxBytes
}

// budget counts the bytes of the answers of one operation, and notes
// whether the server refused the credentials.
type budget struct {
	mu       sync.Mutex
	left     int64
	exceeded bool
	refused  bool
}

func (b *budget) take(n int) bool {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.left -= int64(n)
	if b.left < 0 {
		b.exceeded = true
	}

	return !b.exceeded
}

func (b *budget) over() bool {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.exceeded
}

func (b *budget) refuse() {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.refused = true
}

func (b *budget) unauthorized() bool {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.refused
}

var errTooLarge = errors.New("the answer is larger than the size budget")

type limitedBody struct {
	io.ReadCloser
	budget *budget
}

func (l *limitedBody) Read(p []byte) (int, error) {
	n, err := l.ReadCloser.Read(p)
	if !l.budget.take(n) {
		return 0, errTooLarge
	}

	return n, err
}

// transport sets the headers of the endpoint on every request, redirects
// included, and bounds the answers.
type transport struct {
	next    http.RoundTripper
	headers map[string]string
	budget  *budget
}

func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	for name, value := range t.headers {
		req.Header.Set(name, value)
	}

	res, err := t.next.RoundTrip(req)
	if err != nil {
		return nil, err
	}

	if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden {
		t.budget.refuse()
	}

	res.Body = &limitedBody{ReadCloser: res.Body, budget: t.budget}

	return res, nil
}

func (c *Client) connect(ctx context.Context, endpoint port.MCPEndpoint) (*sdk.ClientSession, *budget, error) {
	base := c.HTTP
	if base == nil {
		base = http.DefaultClient
	}

	next := base.Transport
	if next == nil {
		next = http.DefaultTransport
	}

	limit := &budget{left: c.maxBytes()}

	httpClient := &http.Client{
		Transport:     &transport{next: next, headers: endpoint.Headers, budget: limit},
		CheckRedirect: base.CheckRedirect,
		Jar:           nil,
	}

	if httpClient.CheckRedirect == nil {
		httpClient.CheckRedirect = func(*http.Request, []*http.Request) error {
			return errors.New("redirects are not followed")
		}
	}

	version := c.Version
	if version == "" {
		version = "dev"
	}

	client := sdk.NewClient(&sdk.Implementation{Name: "lightness", Version: version}, &sdk.ClientOptions{
		// No roots, no sampling, no elicitation: lightness only calls tools.
		Capabilities: &sdk.ClientCapabilities{},
	})

	session, err := client.Connect(ctx, &sdk.StreamableClientTransport{
		Endpoint:             endpoint.URL,
		HTTPClient:           httpClient,
		DisableStandaloneSSE: true,
		MaxRetries:           -1,
		MaxEventSize:         int(c.maxBytes()),
	}, nil)
	if err != nil {
		return nil, limit, failure(ctx, limit, err, port.MCPUnreachable)
	}

	return session, limit, nil
}

// failure classifies an error of the SDK. Its message comes from the SDK:
// it holds the address, never the headers.
func failure(ctx context.Context, limit *budget, err error, otherwise port.MCPFailureKind) error {
	kind := otherwise

	switch {
	case limit.over():
		kind = port.MCPTooLarge
	case limit.unauthorized():
		kind = port.MCPUnauthorized
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		kind = port.MCPTimeout
	case ctx.Err() != nil:
		kind = port.MCPCancelled
	}

	return errors.WithStack(&port.MCPError{Kind: kind, Detail: err.Error()})
}

// ListTools implements port.MCPClient.
func (c *Client) ListTools(ctx context.Context, endpoint port.MCPEndpoint) ([]port.MCPToolDescription, error) {
	session, limit, err := c.connect(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	defer func() { _ = session.Close() }()

	var tools []port.MCPToolDescription

	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			return nil, failure(ctx, limit, err, port.MCPProtocol)
		}

		if len(tools) >= maxTools {
			break
		}

		input, err := json.Marshal(tool.InputSchema)
		if err != nil {
			return nil, errors.WithStack(&port.MCPError{Kind: port.MCPProtocol, Detail: "unreadable input schema of " + tool.Name})
		}

		description := port.MCPToolDescription{Name: tool.Name, Description: tool.Description, Input: input}
		if tool.Annotations != nil {
			description.Annotations = model.MCPAnnotations{
				ReadOnly: tool.Annotations.ReadOnlyHint, Destructive: tool.Annotations.DestructiveHint, OpenWorld: tool.Annotations.OpenWorldHint,
			}
		}

		tools = append(tools, description)
	}

	return tools, nil
}

// CallTool implements port.MCPClient. A failure of the connection is
// MCPUnreachable: the tool was not called. Past it, the call may have
// reached the server.
func (c *Client) CallTool(ctx context.Context, endpoint port.MCPEndpoint, name string, arguments json.RawMessage) (*port.MCPCallResult, error) {
	session, limit, err := c.connect(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	defer func() { _ = session.Close() }()

	res, err := session.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: arguments})
	if err != nil {
		return nil, failure(ctx, limit, err, port.MCPProtocol)
	}

	result := &port.MCPCallResult{IsError: res.IsError}

	if res.StructuredContent != nil {
		structured, err := json.Marshal(res.StructuredContent)
		if err == nil {
			result.Structured = structured
		}
	}

	for _, content := range res.Content {
		switch content := content.(type) {
		case *sdk.TextContent:
			result.Content = append(result.Content, port.MCPContent{Type: "text", Text: content.Text})
		case *sdk.ImageContent:
			result.Content = append(result.Content, port.MCPContent{Type: "image", Data: content.Data, MIMEType: content.MIMEType})
		case *sdk.AudioContent:
			result.Content = append(result.Content, port.MCPContent{Type: "audio", Data: content.Data, MIMEType: content.MIMEType})
		case *sdk.ResourceLink:
			result.Content = append(result.Content, port.MCPContent{Type: "resource_link", URI: content.URI, Name: content.Name, MIMEType: content.MIMEType})
		case *sdk.EmbeddedResource:
			if content.Resource == nil {
				continue
			}

			entry := port.MCPContent{Type: "resource", URI: content.Resource.URI, MIMEType: content.Resource.MIMEType, Text: content.Resource.Text}
			if len(content.Resource.Blob) > 0 {
				entry.Data = content.Resource.Blob
			}

			result.Content = append(result.Content, entry)
		}
	}

	return result, nil
}
