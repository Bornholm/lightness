package http

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/pkg/errors"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/internal/http/view"
)

// The page where a user gives their own credentials for the MCP servers in
// a personal mode: a key, or a linked OAuth account. Every handler acts on
// the credential of the signed-in user and nobody else's.
func (s *Server) mountConnections() {
	if s.MCP == nil {
		return
	}

	s.mux.Handle("GET /connections", s.Authenticated(s.handleConnections))
	s.mux.Handle("POST /connections/key", s.Authenticated(s.handleConnectionKey))
	s.mux.Handle("POST /connections/remove", s.Authenticated(s.handleConnectionRemove))
	s.mux.Handle("POST /connections/test", s.Authenticated(s.handleConnectionTest))
	// A link, as for the LLM accounts: the policy of the pages lets a form
	// post only to this site, and the authorization server is elsewhere.
	s.mux.Handle("GET /mcp/{server}/link", s.Authenticated(s.handleConnectionLink))
	s.mux.Handle("GET /mcp/{server}/callback", s.Authenticated(s.handleConnectionCallback))
}

const connectionsPage = service.ConnectionsPage

// mcpRedirectURL is where the authorization server sends the browser back.
// It comes from the configured base URL, never from the request.
func (s *Server) mcpRedirectURL(serverID string) string {
	return s.BaseURL + "/mcp/" + url.PathEscape(serverID) + "/callback"
}

func (s *Server) handleConnections(w http.ResponseWriter, r *http.Request) {
	connections, err := s.MCP.Connections(r.Context(), PrincipalFrom(r.Context()))
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	data := view.ConnectionsData{Page: s.Page(r, "Mes connexions", view.ActiveMyConnections), Connections: connections}

	if err := s.MCP.PersonalAvailable(r.Context()); err != nil {
		data.Unavailable = service.PersonalUnavailable(err)
	}

	data.FlashKind, data.Flash = flash(r)

	render(w, r, http.StatusOK, view.Connections(data))
}

// failConnection answers an error of the page: a message for what the user
// can act on, the error page for the rest. No message quotes a key.
func (s *Server) failConnection(w http.ResponseWriter, r *http.Request, err error) {
	var config *service.MCPConfigError

	switch {
	case errors.As(err, &config):
		flashRedirect(w, r, connectionsPage, "danger", config.Message)
	case errors.Is(err, port.ErrNoEncryptionKey):
		flashRedirect(w, r, connectionsPage, "danger", service.PersonalUnavailable(err))
	default:
		s.pageError(w, r, err)
	}
}

func (s *Server) handleConnectionKey(w http.ResponseWriter, r *http.Request) {
	id := r.PostFormValue("server")

	server, err := s.MCP.SetUserKey(r.Context(), PrincipalFrom(r.Context()), id, r.PostFormValue("key"))
	if err != nil {
		s.failConnection(w, r, err)

		return
	}

	s.audit(r, "mcp.credential.save", server.ID, "ok")
	flashRedirect(w, r, connectionsPage, "ok", "Clé enregistrée pour « "+connectionLabel(server)+" ». « Tester » vérifie que le serveur l'accepte.")
}

func (s *Server) handleConnectionRemove(w http.ResponseWriter, r *http.Request) {
	id := r.PostFormValue("server")

	server, err := s.MCP.RemoveCredential(r.Context(), PrincipalFrom(r.Context()), id)
	if err != nil {
		s.failConnection(w, r, err)

		return
	}

	action, message := "mcp.credential.delete", "Clé retirée."
	if server != nil && server.AuthMode == model.MCPAuthOAuthUser {
		action, message = "mcp.credential.unlink", "Compte délié."
	}

	s.audit(r, action, id, "ok")
	flashRedirect(w, r, connectionsPage, "ok", message+" Le serveur ne reçoit plus rien de votre part.")
}

func (s *Server) handleConnectionTest(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()

	server, err := s.MCP.TestConnection(ctx, PrincipalFrom(r.Context()), r.PostFormValue("server"))
	if server == nil {
		s.failConnection(w, r, err)

		return
	}

	var (
		reauth *service.MCPReauthError
		failed *service.MCPTestError
	)

	switch {
	case err == nil:
		s.audit(r, "mcp.credential.test", server.ID, "ok")
		flashRedirect(w, r, connectionsPage, "ok", "Connexion à « "+connectionLabel(server)+" » réussie : le serveur a accepté la demande.")
	case errors.As(err, &reauth):
		s.audit(r, "mcp.credential.test", server.ID, "reauth_required")
		flashRedirect(w, r, connectionsPage, "danger", testRefused(reauth))
	case errors.As(err, &failed):
		s.audit(r, "mcp.credential.test", server.ID, "failed")
		flashRedirect(w, r, connectionsPage, "danger", "Test de « "+connectionLabel(server)+" » en échec : "+failed.Message)
	default:
		s.audit(r, "mcp.credential.test", server.ID, "failed")
		s.failConnection(w, r, err)
	}
}

func testRefused(err *service.MCPReauthError) string {
	label := connectionLabel(err.Server)

	switch {
	case err.Server.AuthMode == model.MCPAuthUserKey && err.Refused:
		return "« " + label + " » a refusé votre clé. Vérifiez-la, ou saisissez-en une autre."
	case err.Server.AuthMode == model.MCPAuthUserKey:
		return "Aucune clé pour « " + label + " ». Saisissez-la d'abord."
	case err.Refused:
		return "« " + label + " » a refusé le jeton de votre compte. Reliez-le de nouveau."
	case err.Expired:
		return "L'autorisation pour « " + label + " » a expiré et n'a pas pu être renouvelée. Reliez votre compte de nouveau."
	default:
		return "Aucun compte relié pour « " + label + " ». Reliez-le d'abord."
	}
}

func connectionLabel(server *model.MCPServer) string {
	if server.Label != "" {
		return server.Label
	}

	return server.ID
}

func (s *Server) handleConnectionLink(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("server")

	target, err := s.MCP.BeginAuthorization(r.Context(), PrincipalFrom(r.Context()), id, s.mcpRedirectURL(id))
	if err != nil {
		s.audit(r, "mcp.credential.link", id, "failed")
		s.failConnection(w, r, err)

		return
	}

	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *Server) handleConnectionCallback(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("server")
	query := r.URL.Query()

	if answer := query.Get("error"); answer != "" {
		// The state is spent all the same: it is good for one callback.
		_, _ = s.MCP.CompleteAuthorization(r.Context(), PrincipalFrom(r.Context()), id, query.Get("state"), "", s.mcpRedirectURL(id))
		slog.WarnContext(r.Context(), "mcp account link refused", slog.String("server", id), slog.String("answer", answer))
		s.audit(r, "mcp.credential.link", id, "failed")
		flashRedirect(w, r, connectionsPage, "danger", "Le serveur d'autorisation a refusé la liaison du compte.")

		return
	}

	server, err := s.MCP.CompleteAuthorization(r.Context(), PrincipalFrom(r.Context()), id, query.Get("state"), query.Get("code"), s.mcpRedirectURL(id))

	switch {
	case errors.Is(err, service.ErrAuthorizationFlow):
		s.audit(r, "mcp.credential.link", id, "refused")
		flashRedirect(w, r, connectionsPage, "danger", "Cette liaison n'a pas été demandée depuis cette session, ou elle a déjà servi. Recommencez depuis cette page.")
	case errors.Is(err, port.ErrNotFound):
		http.NotFound(w, r)
	case err != nil:
		// The cause holds the address of the token endpoint, never a
		// token: the exchange failed, so there is none.
		slog.WarnContext(r.Context(), "mcp account link failed", slog.String("server", id), slog.Any("error", err))
		s.audit(r, "mcp.credential.link", id, "failed")
		flashRedirect(w, r, connectionsPage, "danger", "La liaison du compte a échoué. Réessayez.")
	default:
		s.audit(r, "mcp.credential.link", id, "ok")
		flashRedirect(w, r, connectionsPage, "ok", "Compte relié pour « "+connectionLabel(server)+" ».")
	}
}
