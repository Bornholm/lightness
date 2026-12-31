// Package http is the web server: pages, API and the authorization boundary.
package http

import (
	"compress/gzip"
	"context"
	"embed"
	"encoding/json"
	"io/fs"
	"log/slog"
	"net/http"

	"github.com/bornholm/lightness/internal/adapter/storage"
	"github.com/bornholm/lightness/internal/adapter/storage/gdrive"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/internal/definitions"
	"github.com/pkg/errors"
)

//go:embed assets
var assetsFS embed.FS

// distFS holds the workspace application and the WebAssembly module, built
// by make web and make wasm. Only a placeholder is committed: without the
// build, the server runs and the workspace page falls back to its settings.
//
//go:embed all:dist
var distFS embed.FS

// appBuilt tells whether the workspace application was built into the
// binary.
func appBuilt() bool {
	for _, name := range []string{"dist/workspace.js", "dist/share.js", "dist/lightness.wasm"} {
		if _, err := fs.Stat(distFS, name); err != nil {
			return false
		}
	}

	return true
}

// shellSize is the size of the shell the page downloads, 0 without it.
func shellSize() int64 {
	info, err := fs.Stat(distFS, "dist/lightness.wasm")
	if err != nil {
		return 0
	}

	return info.Size()
}

// Options is everything the server needs. The composition root fills it.
type Options struct {
	BaseURL string

	Access *service.Access
	LLM    *service.LLM

	Workspaces    *service.Workspaces
	Conversations *service.Conversations
	// Onboarding follows the first steps of the users. It is required.
	Onboarding *service.Onboarding
	// MCP is the catalog of the remote MCP servers.
	MCP        *service.MCP
	Extensions *service.Extensions
	// Definitions applies the directory of definitions: the templates,
	// the skills and the modules of the shell.
	Definitions *definitions.Syncer
	// ShellModules is the catalogue of WebAssembly modules of the shell.
	ShellModules *service.ShellModules
	Previews     *service.Previews
	// Shares makes the public links. Without it nothing can be shared.
	Shares *service.Shares
	// Renders takes screenshots of published pages and prints them to
	// PDF. Nil, or without a renderer, the route answers 503.
	Renders        *service.Renders
	WorkspaceStore port.WorkspaceStore
	Storages       *storage.Factory
	// ReadLocations are the trees of files the jobs of plugins may read.
	ReadLocations port.ReadLocationStore
	// PluginObjects are what people create for the plugins, and PluginJobs the
	// jobs that work on them.
	PluginObjects *service.PluginObjects
	PluginJobs    *service.PluginJobs
	// PersonalStorages serves the locations users keep for themselves.
	PersonalStorages *service.PersonalStorages
	// PersonalReads keeps the read-only locations of the users.
	PersonalReads *service.PersonalReads

	Policies port.PolicyStore
	LLMStore port.LLMStore
	Audit    port.AuditStore
	Tokens   port.UserTokens

	IdentityProviders []port.IdentityProvider

	// Ping reports whether the application storage answers.
	Ping func(ctx context.Context) error

	// Extra lets later phases mount their routes without this package
	// knowing them. Each function receives the server to use its
	// middlewares.
	Extra []func(s *Server)
}

// Server routes requests. Every protected route goes through authenticated or
// admin, and every decision is taken here, never in the interface.
type Server struct {
	Options

	mux     *http.ServeMux
	idps    map[string]port.IdentityProvider
	secure  bool
	handler http.Handler
}

// New builds the server and its routes.
func New(opts Options) (*Server, error) {
	s := &Server{
		Options: opts,
		mux:     http.NewServeMux(),
		idps:    map[string]port.IdentityProvider{},
		secure:  len(opts.BaseURL) >= 8 && opts.BaseURL[:8] == "https://",
	}

	for _, idp := range opts.IdentityProviders {
		s.idps[idp.Name()] = idp
	}

	assets, err := fs.Sub(assetsFS, "assets")
	if err != nil {
		return nil, errors.WithStack(err)
	}

	s.mux.Handle("GET /assets/", http.StripPrefix("/assets/", newStaticFiles(assets)))

	dist, err := fs.Sub(distFS, "dist")
	if err != nil {
		return nil, errors.WithStack(err)
	}

	s.mux.Handle("GET /app/", http.StripPrefix("/app/", newStaticFiles(dist)))
	s.mux.HandleFunc("GET /healthz", s.handleHealth)

	s.mountAuth()
	s.mountWorkspaces()
	s.mountWorkspacePages()
	s.mountPersonalStorages()
	s.mountPersonalReads()
	s.mountShellModules()
	s.mountModuleCollections()
	s.mountShellTools()
	s.mountConversation()
	s.mountExtensions()
	s.mountPreview()
	s.mountRender()
	s.mountShares()
	s.mountAPI()
	s.mountAdmin()
	s.mountUsers()
	s.mountDefinitions()
	s.mountCollections()
	s.mountMCP()
	s.mountConnections()
	s.mountOnboarding()

	for _, mount := range opts.Extra {
		mount(s)
	}

	s.handler = s.securityHeaders(s.recoverer(s.mux))

	return s, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.handler.ServeHTTP(w, r)
}

// Handle registers a route. Later phases use it from Options.Extra.
func (s *Server) Handle(pattern string, handler http.Handler) {
	s.mux.Handle(pattern, handler)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if s.Ping != nil {
		if err := s.Ping(r.Context()); err != nil {
			slog.ErrorContext(r.Context(), "health check failed", slog.Any("error", err))
			http.Error(w, "unavailable", http.StatusServiceUnavailable)

			return
		}
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("ok\n"))
}

// apiError is the body of every API error.
type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	// Rule names the policy that decided, for the administrator. It never
	// carries the content of the policy.
	Rule string `json:"rule,omitempty"`
	// Reason is the stable code behind a refusal.
	Reason string `json:"reason,omitempty"`
	// ProviderID is set by reauth_required.
	ProviderID string `json:"provider_id,omitempty"`
	// Path and Limit locate a refused batch.
	Path  string `json:"path,omitempty"`
	Limit string `json:"limit,omitempty"`
}

func commitMessage(e *service.CommitError) string {
	switch e.Code {
	case service.CommitLeaseLost:
		return "Un autre onglet a repris l'écriture de ce workspace. Celui-ci est en lecture seule."
	case service.CommitRevisionConflict:
		return "Le workspace a changé entre-temps. Rechargez-le."
	case service.CommitStaleRead:
		return "Le fichier " + e.Path + " a changé depuis sa lecture. Il faut le relire avant de le modifier."
	case service.CommitQuota:
		return "Limite dépassée (" + e.Limit + "). Rien n'a été enregistré."
	case service.CommitInvalidPath:
		return "Chemin refusé : " + e.Path
	case service.CommitMissingBlob:
		return "Un contenu annoncé n'a pas été reçu intact. Rien n'a été enregistré."
	default:
		return "Lot refusé."
	}
}

// WriteJSON writes a JSON response.
func WriteJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

// writeJSONGzip is WriteJSON for a large answer: compressed as it goes when
// the client takes it.
func writeJSONGzip(w http.ResponseWriter, r *http.Request, status int, value any) {
	w.Header().Add("Vary", "Accept-Encoding")

	if !acceptsGzip(r.Header.Get("Accept-Encoding")) {
		WriteJSON(w, status, value)

		return
	}

	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Encoding", "gzip")
	w.WriteHeader(status)

	writer := gzip.NewWriter(w)
	_ = json.NewEncoder(writer).Encode(value)
	_ = writer.Close()
}

func writeAPIError(w http.ResponseWriter, status int, e apiError) {
	WriteJSON(w, status, map[string]apiError{"error": e})
}

// WriteError maps an error to an API response. Unknown errors are logged and
// answered with a generic 500: an internal message must not reach the client.
func (s *Server) WriteError(w http.ResponseWriter, r *http.Request, err error) {
	var (
		modelErr    *service.ModelNotAllowedError
		reauthErr   *service.ReauthRequiredError
		deniedErr   *service.AccessDeniedError
		policyErr   *service.ForbiddenError
		commitErr   *service.CommitError
		unavailable *service.UnavailableError
		dependency  *service.DependencyError
		cleanup     *service.CleanupPendingError
		turnErr     *service.TurnError
		upstream    *service.UpstreamFailure
		shareErr    *service.ShareError
	)

	if message := googleMessage(err); message != "" {
		// The user can act on it: the generic answer would not say how.
		slog.WarnContext(r.Context(), "storage refused a request", slog.String("error", err.Error()))

		answer := apiError{Code: "storage_unavailable", Message: message}
		switch {
		case errors.Is(err, port.ErrStorageFull):
			// Not for the browser to send again as it is: what the user removes
			// to make room has to go with the next save.
			answer.Code = "storage_full"
		case !errors.Is(err, gdrive.ErrQuota) && !errors.Is(err, service.ErrGoogleDriveOff):
			answer.Reason = service.ReasonAccount
		}
		writeAPIError(w, http.StatusConflict, answer)

		return
	}

	switch {
	case errors.As(err, &turnErr):
		status := http.StatusConflict

		switch turnErr.Code {
		case service.ModelRequired, service.ContextTooLarge, service.InvalidResponse, service.InvalidSummary, service.NothingToDo, service.CommandFailed, service.CommandSends, service.InvalidRewind, service.NoModelForObjects:
			status = http.StatusUnprocessableEntity
		case service.UnknownToolCall, service.UnknownCommand:
			status = http.StatusNotFound
		}

		writeAPIError(w, status, apiError{Code: string(turnErr.Code), Message: turnErr.Message})
	case errors.As(err, &upstream):
		slog.WarnContext(r.Context(), "provider failure", slog.String("error", upstream.Err.Error()))
		writeAPIError(w, http.StatusBadGateway, apiError{
			Code: string(service.ProviderUnavailable), Message: service.ProviderFailureMessage(upstream.Err),
		})
	case errors.As(err, &shareErr):
		writeAPIError(w, http.StatusUnprocessableEntity, apiError{Code: shareErr.Code, Message: shareErr.Message})
	case errors.As(err, &modelErr):
		writeAPIError(w, http.StatusForbidden, apiError{
			Code:    "model_not_allowed",
			Message: modelMessage(modelErr),
			Rule:    modelErr.Decision.Rule,
			Reason:  string(modelErr.Decision.Reason),
		})
	case errors.As(err, &reauthErr):
		writeAPIError(w, http.StatusConflict, apiError{
			Code:       "reauth_required",
			Message:    "Reliez de nouveau votre compte à ce fournisseur.",
			ProviderID: reauthErr.ProviderID,
		})
	case errors.As(err, &commitErr):
		status := http.StatusConflict
		if commitErr.Code == service.CommitInvalidPath || commitErr.Code == service.CommitInvalid ||
			commitErr.Code == service.CommitQuota || commitErr.Code == service.CommitMissingBlob {
			status = http.StatusUnprocessableEntity
		}

		writeAPIError(w, status, apiError{
			Code: string(commitErr.Code), Message: commitMessage(commitErr), Path: commitErr.Path, Limit: commitErr.Limit,
		})
	case errors.As(err, &unavailable):
		writeAPIError(w, http.StatusServiceUnavailable, apiError{
			Code: "storage_unavailable", Message: "L'emplacement de stockage de ce workspace n'est pas disponible.", Reason: unavailable.Reason,
		})
	case errors.As(err, &dependency):
		writeAPIError(w, http.StatusUnprocessableEntity, apiError{
			Code:    "missing_dependency",
			Message: "Ce modèle a besoin de « " + dependency.ID + " », qui n'est pas disponible pour vous.",
			Reason:  string(dependency.Kind), Path: dependency.ID,
		})
	case errors.As(err, &cleanup):
		writeAPIError(w, http.StatusAccepted, apiError{
			Code:    "cleanup_pending",
			Message: "Le workspace est supprimé, mais le nettoyage du stockage a échoué. Un administrateur doit le relancer.",
		})
	case errors.As(err, &policyErr):
		writeAPIError(w, http.StatusForbidden, apiError{
			Code:    "forbidden",
			Message: policyErr.Message(),
			Rule:    policyErr.Decision.Rule,
			Reason:  string(policyErr.Decision.Reason),
		})
	case errors.As(err, &deniedErr):
		writeAPIError(w, http.StatusForbidden, apiError{
			Code:    "access_denied",
			Message: "Votre accès à cette instance a été retiré.",
			Reason:  string(deniedErr.Affiliation.Reason),
		})
	case errors.Is(err, service.ErrUnauthenticated):
		writeAPIError(w, http.StatusUnauthorized, apiError{Code: "unauthenticated", Message: "Connectez-vous."})
	case errors.Is(err, port.ErrNotFound):
		writeAPIError(w, http.StatusNotFound, apiError{Code: "not_found", Message: "Introuvable."})
	case errors.Is(err, port.ErrConflict):
		writeAPIError(w, http.StatusConflict, apiError{Code: "conflict", Message: "L'état a changé entre-temps. Rechargez."})
	case errors.Is(err, port.ErrInvalid):
		writeAPIError(w, http.StatusBadRequest, apiError{Code: "invalid", Message: "Requête invalide."})
	default:
		slog.ErrorContext(r.Context(), "request failed", slog.String("path", r.URL.Path), slog.Any("error", err))
		writeAPIError(w, http.StatusInternalServerError, apiError{Code: "internal", Message: "Erreur interne."})
	}
}
