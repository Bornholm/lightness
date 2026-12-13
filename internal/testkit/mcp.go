package testkit

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/bornholm/lightness/internal/adapter/netguard"
	"github.com/bornholm/lightness/internal/adapter/oauthflow"
	"github.com/bornholm/lightness/internal/adapter/secret"
	"github.com/bornholm/lightness/internal/core/service"
	mcpclient "github.com/bornholm/lightness/internal/mcp"
)

// MCPDocument is a document of the fake knowledge base.
type MCPDocument struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Text  string `json:"text"`
}

// MCPDocuments are the documents the fake MCP server searches.
var MCPDocuments = []MCPDocument{
	{ID: "doc-1", Title: "Facture 2026-001", Text: "Facture de la société Durand pour l'audit annuel."},
	{ID: "doc-2", Title: "Contrat de maintenance", Text: "Contrat signé avec la société Durand, renouvelé chaque année."},
	{ID: "doc-3", Title: "Compte rendu du comité", Text: "Le comité a validé le budget de la maintenance."},
	{ID: "doc-4", Title: "Facture 2026-002", Text: "Facture de la société Martin pour la formation."},
}

// MCPCall is a call the fake MCP server received.
type MCPCall struct {
	Tool      string
	Arguments map[string]any
	Headers   http.Header
	// Cancelled tells that the caller went away while the tool ran.
	Cancelled bool
}

// MCPServer is a fake MCP server, built with the official SDK, stateless
// like amx: a knowledge base with a search, a slow action that changes
// something, an image and a tool that fails.
type MCPServer struct {
	*httptest.Server

	// URL of the Streamable HTTP endpoint.
	Endpoint string

	mu       sync.Mutex
	requests []http.Header
	calls    []MCPCall
	dropped  int
	server   *sdk.Server
	// Started receives the name of a tool when its call begins, if set.
	Started chan string
	// Release ends a call of push that waits. Nil: push answers at once.
	Release   chan struct{}
	authorize func(header http.Header) bool
}

// RequireAuthorization makes the server answer 401 to a request the
// function refuses, before it reaches the protocol.
func (f *MCPServer) RequireAuthorization(authorize func(header http.Header) bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.authorize = authorize
}

type searchInput struct {
	Query       string `json:"query" jsonschema:"text to look for"`
	Limit       int    `json:"limit,omitempty" jsonschema:"most results to return"`
	WorkspaceID string `json:"workspace_id,omitempty" jsonschema:"workspace the search is made for"`
}

type searchOutput struct {
	Items []MCPDocument `json:"items"`
}

type pushInput struct {
	ID string `json:"id" jsonschema:"identifier of the record"`
}

// NewMCPServer starts the fake server. Its endpoint is /mcp.
func NewMCPServer(t *testing.T) *MCPServer {
	t.Helper()

	f := &MCPServer{server: sdk.NewServer(&sdk.Implementation{Name: "fake-crm", Version: "1.0.0"}, nil)}
	f.SetSearchDescription("Search the documents of the knowledge base. Each result gives the document and its text.")

	destructive := true

	sdk.AddTool(f.server, &sdk.Tool{
		Name: "push", Description: "Send a record to the remote system, which changes it.",
		Annotations: &sdk.ToolAnnotations{DestructiveHint: &destructive},
	}, func(ctx context.Context, req *sdk.CallToolRequest, in pushInput) (*sdk.CallToolResult, any, error) {
		index := f.record(req, "push")

		if f.Release != nil {
			select {
			case <-ctx.Done():
				f.mu.Lock()
				f.calls[index].Cancelled = true
				f.mu.Unlock()

				return nil, nil, ctx.Err()
			case <-f.Release:
			}
		}

		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "record " + in.ID + " sent"}}}, nil, nil
	})

	sdk.AddTool(f.server, &sdk.Tool{
		Name: "image", Description: "Return the logo of the company.", Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true},
	}, func(_ context.Context, req *sdk.CallToolRequest, _ struct{}) (*sdk.CallToolResult, any, error) {
		f.record(req, "image")

		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.ImageContent{Data: []byte("\x89PNG\r\n\x1a\nfake"), MIMEType: "image/png"}}}, nil, nil
	})

	sdk.AddTool(f.server, &sdk.Tool{
		Name: "broken", Description: "Always fails.", Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true},
	}, func(_ context.Context, req *sdk.CallToolRequest, _ struct{}) (*sdk.CallToolResult, any, error) {
		f.record(req, "broken")

		return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: "the index is being rebuilt"}}}, nil, nil
	})

	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return f.server },
		&sdk.StreamableHTTPOptions{Stateless: true, JSONResponse: true})

	mux := http.NewServeMux()
	mux.Handle("/mcp", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.requests = append(f.requests, r.Header.Clone())
		authorize := f.authorize
		f.mu.Unlock()

		if authorize != nil && !authorize(r.Header) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="fake-crm"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)

			return
		}

		served := make(chan struct{})
		defer close(served)

		// A caller that goes away before the answer cancels the request.
		go func() {
			select {
			case <-r.Context().Done():
				select {
				case <-served:
				default:
					f.mu.Lock()
					f.dropped++
					f.mu.Unlock()
				}
			case <-served:
			}
		}()

		handler.ServeHTTP(w, r)
	}))

	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	f.Endpoint = f.URL + "/mcp"

	return f
}

// SetSearchDescription changes what the search tool says of itself, as a
// server that changes a description after its approval would.
func (f *MCPServer) SetSearchDescription(description string) {
	sdk.AddTool(f.server, &sdk.Tool{
		Name: "search", Description: description, Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true},
	}, func(_ context.Context, req *sdk.CallToolRequest, in searchInput) (*sdk.CallToolResult, searchOutput, error) {
		f.record(req, "search")

		out := searchOutput{Items: []MCPDocument{}}
		words := strings.Fields(strings.ToLower(in.Query))

		for _, document := range MCPDocuments {
			text := strings.ToLower(document.Title + " " + document.Text)

			for _, word := range words {
				if strings.Contains(text, word) {
					out.Items = append(out.Items, document)

					break
				}
			}

			if in.Limit > 0 && len(out.Items) >= in.Limit {
				break
			}
		}

		return nil, out, nil
	})
}

func (f *MCPServer) record(req *sdk.CallToolRequest, tool string) int {
	call := MCPCall{Tool: tool}

	if req != nil && req.Params != nil {
		_ = json.Unmarshal(req.Params.Arguments, &call.Arguments)
	}

	if req != nil && req.Extra != nil {
		call.Headers = req.Extra.Header.Clone()
	}

	f.mu.Lock()
	f.calls = append(f.calls, call)
	index := len(f.calls) - 1
	started := f.Started
	f.mu.Unlock()

	if started != nil {
		started <- tool
	}

	return index
}

// Calls returns the calls of tools received so far.
func (f *MCPServer) Calls() []MCPCall {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]MCPCall(nil), f.calls...)
}

// Count returns how many calls a tool received.
func (f *MCPServer) Count(tool string) int {
	n := 0

	for _, call := range f.Calls() {
		if call.Tool == tool {
			n++
		}
	}

	return n
}

// Dropped counts the requests whose caller went away before the answer.
func (f *MCPServer) Dropped() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.dropped
}

// Requests returns the headers of every HTTP request received.
func (f *MCPServer) Requests() []http.Header {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]http.Header(nil), f.requests...)
}

// MCPLoopback points the MCP client of a test, and its OAuth client, at the
// loopback address the fake servers listen on, as
// LIGHTNESS_MCP_ALLOWED_HOSTS=127.0.0.1 would.
func MCPLoopback(m *service.MCP) {
	hosts := []string{"127.0.0.1"}
	guard := &netguard.Guard{AllowedHosts: hosts, PlainHTTP: true}

	m.AllowedHosts = hosts
	m.Client = &mcpclient.Client{HTTP: guard.Client()}
	m.OAuth = &oauthflow.Client{Flow: oauthflow.Flow{HTTP: guard.Client()}, Secrets: secret.Resolver{}}
}
