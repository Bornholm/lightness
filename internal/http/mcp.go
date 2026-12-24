package http

import (
	"context"
	"encoding/base64"
	"net/http"
	"strings"
	"time"

	"github.com/pkg/errors"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/internal/http/view"
)

func (s *Server) mountMCP() {
	// The shell of a Worker runs these as remote commands of hardness: it
	// lists them at GET {base}/ and runs one at POST {base}/{name}.
	s.mux.Handle("GET /api/workspaces/{id}/shell-calls/{$}", s.Authenticated(s.handleShellCommands))
	s.mux.Handle("POST /api/workspaces/{id}/shell-calls/{command}", bearerCSRF(s.Authenticated(s.handleShellCall)))

	if s.MCP == nil {
		return
	}

	s.mux.Handle("GET /admin/mcp", s.Admin(s.handleMCP))
	s.mux.Handle("POST /admin/mcp/servers", s.Admin(s.handleMCPServerSave))
	s.mux.Handle("POST /admin/mcp/servers/toggle", s.Admin(s.handleMCPServerToggle))
	s.mux.Handle("POST /admin/mcp/servers/delete", s.Admin(s.handleMCPServerDelete))
	s.mux.Handle("POST /admin/mcp/servers/refresh", s.Admin(s.handleMCPServerRefresh))
	s.mux.Handle("POST /admin/mcp/tools/approve", s.Admin(s.handleMCPToolApprove))
	s.mux.Handle("POST /admin/mcp/tools/suspend", s.Admin(s.handleMCPToolSuspend))
}

// bearerCSRF takes the token of the session from the Authorization header,
// where the remote commands of hardness put it: they cannot name another
// header.
func bearerCSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok && r.Header.Get("X-CSRF-Token") == "" {
			r.Header.Set("X-CSRF-Token", token)
		}

		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleShellCommands(w http.ResponseWriter, r *http.Request) {
	commands, err := s.Conversations.ShellCommands(r.Context(), PrincipalFrom(r.Context()), r.PathValue("id"))
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	WriteJSON(w, http.StatusOK, commands)
}

// maxShellCallBytes bounds a call: the 4 MiB of standard input hardness
// hands over, in base64, and the arguments.
const maxShellCallBytes = 6 << 20

// shellAnswer is the answer the remote commands of hardness read.
type shellAnswer struct {
	Stdout   string `json:"stdout,omitempty"`
	Stderr   string `json:"stderr,omitempty"`
	ExitCode int    `json:"exit_code"`
	Error    string `json:"error,omitempty"`
}

func (s *Server) handleShellCall(w http.ResponseWriter, r *http.Request) {
	principal := PrincipalFrom(r.Context())
	started := s.Access.Clock()

	var req struct {
		Args  []string `json:"args"`
		Stdin string   `json:"stdin"`
	}

	if err := DecodeJSON(w, r, maxShellCallBytes, &req); err != nil {
		WriteJSON(w, http.StatusBadRequest, shellAnswer{Error: "the call is not readable"})

		return
	}

	stdin, err := base64.StdEncoding.DecodeString(req.Stdin)
	if err != nil {
		WriteJSON(w, http.StatusBadRequest, shellAnswer{Error: "the standard input is not base64"})

		return
	}

	outcome, err := s.Conversations.RunShellCall(r.Context(), principal, r.PathValue("id"),
		service.ShellCall{Command: r.PathValue("command"), Args: req.Args, Stdin: stdin})

	entry := &model.AuditEntry{
		Actor: principal.User.ID, WorkspaceID: r.PathValue("id"), Action: "tool.shell", Target: r.PathValue("command"),
		Decision: "allowed", Status: "failed", StartedAt: started, DurationMs: s.Access.Clock().Sub(started).Milliseconds(),
	}

	if err == nil {
		if outcome.Tool != "" {
			entry.Target = outcome.Tool
		}

		entry.Decision, entry.Status, entry.CorrelationID = outcome.Decision, outcome.Status, outcome.Correlation
	}

	// The request may be gone: the trace is written anyway.
	_ = s.Audit.AppendAudit(context.WithoutCancel(r.Context()), entry)

	if err != nil {
		// The shell prints the error: the codes of the API mean nothing
		// in a terminal.
		message := "the call failed"
		if status := errorStatus(err); status == http.StatusNotFound || status == http.StatusForbidden {
			message = "this workspace is not reachable"
		}

		WriteJSON(w, http.StatusOK, shellAnswer{Stderr: base64.StdEncoding.EncodeToString([]byte(r.PathValue("command") + ": " + message + "\n")), ExitCode: service.ShellExitRefused})

		return
	}

	WriteJSON(w, http.StatusOK, shellAnswer{
		Stdout:   base64.StdEncoding.EncodeToString(outcome.Stdout),
		Stderr:   base64.StdEncoding.EncodeToString(outcome.Stderr),
		ExitCode: outcome.ExitCode,
	})
}

// errorStatus is the status WriteError would answer.
func errorStatus(err error) int {
	var (
		policyErr *service.ForbiddenError
		denied    *service.AccessDeniedError
	)

	switch {
	case errors.As(err, &policyErr), errors.As(err, &denied):
		return http.StatusForbidden
	case errors.Is(err, port.ErrNotFound):
		return http.StatusNotFound
	default:
		return http.StatusInternalServerError
	}
}

// Administration

const mcpPage = "/admin/mcp"

func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) {
	servers, err := s.MCP.Servers(r.Context(), PrincipalFrom(r.Context()))
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	data := view.MCPData{Page: s.Page(r, "Serveurs MCP", "mcp"), Servers: servers, Variables: service.TemplateVariables, CanSeal: s.canSeal(r.Context())}

	if err := s.MCP.PersonalAvailable(r.Context()); err != nil {
		data.PersonalUnavailable = service.PersonalUnavailable(err)
	}
	data.FlashKind, data.Flash = flash(r)

	render(w, r, http.StatusOK, view.MCP(data))
}

// parseHeaders reads "Name: value" lines.
func parseHeaders(text string) ([]model.MCPHeader, bool) {
	headers := []model.MCPHeader{}

	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}

		name, value, ok := strings.Cut(line, ":")
		if !ok {
			return nil, false
		}

		headers = append(headers, model.MCPHeader{Name: strings.TrimSpace(name), Value: strings.TrimSpace(value)})
	}

	return headers, true
}

// parseImposed reads "argument = value" lines.
func parseImposed(text string) (map[string]string, bool) {
	imposed := map[string]string{}

	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}

		name, value, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(name) == "" {
			return nil, false
		}

		imposed[strings.TrimSpace(name)] = strings.TrimSpace(value)
	}

	return imposed, true
}

// mcpFlash answers a refused form with its reason, and anything else as an
// error of the page.
func (s *Server) mcpFlash(w http.ResponseWriter, r *http.Request, err error) {
	var (
		config  *service.MCPConfigError
		refresh *service.RefreshError
	)

	switch {
	case errors.As(err, &config):
		flashRedirect(w, r, mcpPage, "danger", config.Message)
	case errors.As(err, &refresh):
		flashRedirect(w, r, mcpPage, "danger", refresh.Message)
	default:
		s.pageError(w, r, err)
	}
}

func (s *Server) handleMCPServerSave(w http.ResponseWriter, r *http.Request) {
	headers, ok := parseHeaders(r.PostFormValue("headers"))
	if !ok {
		flashRedirect(w, r, mcpPage, "danger", "Un en-tête par ligne, sous la forme « Nom: valeur ».")

		return
	}

	existing := r.PostFormValue("existing")

	// What is already sealed, for the fields left empty.
	var (
		kept            model.MCPServer
		clientSecretRef string
	)
	if existing != "" {
		stored, err := s.MCP.Store.GetMCPServer(r.Context(), existing)
		if err != nil {
			s.pageError(w, r, err)

			return
		}
		kept = *stored
	}

	secretRef, problem := s.secretRef(r, "secret", "secret_ref", "Secret", kept.SecretRef)
	if problem == "" {
		clientSecretRef, problem = s.secretRef(r, "oauth_client_secret", "oauth_client_secret_ref", "Secret du client", kept.OAuth.ClientSecretRef)
	}
	if problem != "" {
		flashRedirect(w, r, mcpPage, "danger", problem)

		return
	}

	server := &model.MCPServer{
		ID: r.PostFormValue("id"), Label: r.PostFormValue("label"), URL: r.PostFormValue("url"),
		Enabled: r.PostFormValue("enabled") == "true", AuthMode: model.MCPAuthMode(r.PostFormValue("auth_mode")),
		SecretRef: secretRef, Headers: headers,
		KeyHelp: r.PostFormValue("key_help"), KeyURL: r.PostFormValue("key_url"),
		OAuth: model.OAuthClient{
			AuthURL: r.PostFormValue("oauth_auth_url"), TokenURL: r.PostFormValue("oauth_token_url"),
			ClientID: r.PostFormValue("oauth_client_id"), ClientSecretRef: clientSecretRef,
			Scopes: strings.Fields(r.PostFormValue("oauth_scopes")),
		},
	}

	if existing != "" {
		server.ID = existing
	}

	if err := s.MCP.SaveServer(r.Context(), server, existing == ""); err != nil {
		s.mcpFlash(w, r, err)

		return
	}

	s.audit(r, "mcp.server.save", server.ID, "ok")

	message := "Serveur enregistré."
	if existing == "" {
		message = "Serveur ajouté. « Actualiser » liste ses outils, qui restent suspendus jusqu'à leur approbation."
	}

	flashRedirect(w, r, mcpPage, "ok", message)
}

func (s *Server) handleMCPServerToggle(w http.ResponseWriter, r *http.Request) {
	id := r.PostFormValue("id")
	enabled := r.PostFormValue("enabled") == "true"

	if err := s.MCP.SetEnabled(r.Context(), id, enabled); err != nil {
		s.mcpFlash(w, r, err)

		return
	}

	s.audit(r, "mcp.server.toggle", id, "ok")
	flashRedirect(w, r, mcpPage, "ok", "Serveur mis à jour.")
}

func (s *Server) handleMCPServerDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PostFormValue("id")

	if err := s.MCP.DeleteServer(r.Context(), id); err != nil {
		s.mcpFlash(w, r, err)

		return
	}

	s.audit(r, "mcp.server.delete", id, "ok")
	flashRedirect(w, r, mcpPage, "ok", "Serveur supprimé avec ses outils et les connexions personnelles de ses utilisateurs.")
}

func (s *Server) handleMCPServerRefresh(w http.ResponseWriter, r *http.Request) {
	id := r.PostFormValue("id")

	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()

	if err := s.MCP.Refresh(ctx, PrincipalFrom(r.Context()), id); err != nil {
		s.audit(r, "mcp.server.refresh", id, "failed")
		s.mcpFlash(w, r, err)

		return
	}

	s.audit(r, "mcp.server.refresh", id, "ok")
	flashRedirect(w, r, mcpPage, "ok", "Outils actualisés. Un outil nouveau ou modifié reste suspendu jusqu'à son approbation.")
}

func (s *Server) handleMCPToolApprove(w http.ResponseWriter, r *http.Request) {
	imposed, ok := parseImposed(r.PostFormValue("imposed"))
	if !ok {
		flashRedirect(w, r, mcpPage, "danger", "Un argument imposé par ligne, sous la forme « argument = valeur ».")

		return
	}

	server, name := r.PostFormValue("server"), r.PostFormValue("tool")

	err := s.MCP.ApproveTool(r.Context(), server, name, r.PostFormValue("fingerprint"), r.PostFormValue("effect"), imposed)
	if err != nil {
		s.mcpFlash(w, r, err)

		return
	}

	s.audit(r, "mcp.tool.approve", server+"."+name, "ok")
	flashRedirect(w, r, mcpPage, "ok", "Outil « "+server+"."+name+" » approuvé. Autorisez-le dans la politique d'un rôle pour qu'il serve.")
}

func (s *Server) handleMCPToolSuspend(w http.ResponseWriter, r *http.Request) {
	server, name := r.PostFormValue("server"), r.PostFormValue("tool")

	if err := s.MCP.SuspendTool(r.Context(), server, name); err != nil {
		s.mcpFlash(w, r, err)

		return
	}

	s.audit(r, "mcp.tool.suspend", server+"."+name, "ok")
	flashRedirect(w, r, mcpPage, "ok", "Outil « "+server+"."+name+" » suspendu.")
}
