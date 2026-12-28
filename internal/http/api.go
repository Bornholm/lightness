package http

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"

	"github.com/bornholm/genai/llm"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/pkg/errors"
)

func (s *Server) mountAPI() {
	s.mux.Handle("GET /api/me", s.Authenticated(s.handleMe))
	s.mux.Handle("GET /api/models", s.Authenticated(s.handleModels))
	s.mux.Handle("POST /api/llm/completions", s.Authenticated(s.handleCompletion))
	s.mux.Handle("GET /llm/{provider}/link", s.Authenticated(s.handleLinkStart))
	s.mux.Handle("GET /llm/{provider}/callback", s.Authenticated(s.handleLinkCallback))
	s.mux.Handle("POST /api/llm/{provider}/unlink", s.Authenticated(s.handleUnlink))
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	principal := PrincipalFrom(r.Context())

	WriteJSON(w, http.StatusOK, map[string]any{
		"id":           principal.User.ID,
		"display_name": principal.User.DisplayName,
		"email":        principal.User.Email,
		"role":         principal.Role,
		"admin":        principal.IsAdmin(),
		"csrf_token":   principal.CSRFToken,
		"limits":       principal.Policies.Limits(),
	})
}

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	entries, err := s.LLM.Catalog(r.Context(), PrincipalFrom(r.Context()), nil)
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	WriteJSON(w, http.StatusOK, map[string]any{"models": entries})
}

// userTokenProvider loads a provider a user may link: enabled, in user-token
// mode, and exposing at least one model the principal is allowed to use.
// Anything else is a 404, so the endpoint does not reveal the catalog.
func (s *Server) userTokenProvider(r *http.Request) (*model.LLMProvider, error) {
	principal := PrincipalFrom(r.Context())

	provider, err := s.LLMStore.GetProvider(r.Context(), r.PathValue("provider"))
	if err != nil {
		return nil, errors.WithStack(err)
	}

	if !provider.Enabled || provider.AuthMode != model.AuthUserToken {
		return nil, errors.WithStack(port.ErrNotFound)
	}

	entries, err := s.LLM.Catalog(r.Context(), principal, nil)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	for _, entry := range entries {
		if entry.ProviderID == provider.ID {
			return provider, nil
		}
	}

	return nil, errors.WithStack(port.ErrNotFound)
}

func (s *Server) linkRedirectURL(providerID string) string {
	return s.BaseURL + "/llm/" + url.PathEscape(providerID) + "/callback"
}

func (s *Server) handleLinkStart(w http.ResponseWriter, r *http.Request) {
	provider, err := s.userTokenProvider(r)
	if err != nil {
		http.NotFound(w, r)

		return
	}

	f, err := s.newFlow(w, "link", provider.ID, safeNext(r.URL.Query().Get("next")))
	if err != nil {
		s.linkFailed(w, r, err)

		return
	}

	target, err := s.Tokens.AuthURL(r.Context(), provider, f.State, f.Verifier, s.linkRedirectURL(provider.ID))
	if err != nil {
		s.linkFailed(w, r, err)

		return
	}

	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *Server) handleLinkCallback(w http.ResponseWriter, r *http.Request) {
	provider, err := s.userTokenProvider(r)
	if err != nil {
		http.NotFound(w, r)

		return
	}

	f, err := s.takeFlow(w, r, "link", provider.ID)
	if err != nil {
		s.linkFailed(w, r, err)

		return
	}

	if r.URL.Query().Get("error") != "" {
		s.linkFailed(w, r, errors.Errorf("the authorization server answered %q", r.URL.Query().Get("error")))

		return
	}

	principal := PrincipalFrom(r.Context())

	err = s.Tokens.Exchange(r.Context(), principal.User.ID, provider, r.URL.Query().Get("code"), f.Verifier, s.linkRedirectURL(provider.ID))
	if err != nil {
		s.linkFailed(w, r, err)

		return
	}

	http.Redirect(w, r, safeNext(f.Next), http.StatusSeeOther)
}

func (s *Server) linkFailed(w http.ResponseWriter, r *http.Request, err error) {
	slog.WarnContext(r.Context(), "provider link failed", slog.Any("error", err))
	http.Error(w, "La liaison du compte a échoué. Revenez en arrière et réessayez.", http.StatusBadGateway)
}

func (s *Server) handleUnlink(w http.ResponseWriter, r *http.Request) {
	principal := PrincipalFrom(r.Context())

	if err := s.LLMStore.DeleteUserToken(r.Context(), principal.User.ID, r.PathValue("provider")); err != nil {
		s.WriteError(w, r, err)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// SSE writes server-sent events on a response.
type SSE struct {
	w       http.ResponseWriter
	flusher http.Flusher
}

// NewSSE starts an event stream. It returns nil when the connection cannot
// stream.
func NewSSE(w http.ResponseWriter) *SSE {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return nil
	}

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	return &SSE{w: w, flusher: flusher}
}

// Comment writes a line the client ignores: it keeps a proxy from taking a
// silent stream for a dead one.
func (s *SSE) Comment(text string) error {
	if _, err := fmt.Fprintf(s.w, ": %s\n\n", text); err != nil {
		return errors.WithStack(err)
	}

	s.flusher.Flush()

	return nil
}

// Send writes one event.
func (s *SSE) Send(event string, data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return errors.WithStack(err)
	}

	if _, err := fmt.Fprintf(s.w, "event: %s\ndata: %s\n\n", event, raw); err != nil {
		return errors.WithStack(err)
	}

	s.flusher.Flush()

	return nil
}

// DecodeJSON reads a bounded JSON body into value.
func DecodeJSON(w http.ResponseWriter, r *http.Request, limit int64, value any) error {
	body := http.MaxBytesReader(w, r.Body, limit)

	decoder := json.NewDecoder(body)
	if err := decoder.Decode(value); err != nil {
		return errors.Wrap(port.ErrInvalid, err.Error())
	}

	if _, err := decoder.Token(); err != io.EOF {
		return errors.Wrap(port.ErrInvalid, "trailing data after the JSON body")
	}

	return nil
}

// UpstreamError describes a provider failure to the browser without leaking
// what the provider answered: its body may quote the request, credentials
// included.
func UpstreamError(err error) map[string]any {
	var httpErr *llm.HTTPError

	status := 0
	if errors.As(err, &httpErr) {
		status = httpErr.StatusCode
	}

	message := "Le fournisseur n'a pas répondu correctement."
	switch {
	case service.LimitReached(err):
		message = "Le fournisseur refuse de répondre : la limite d'usage ou les crédits de l'abonnement sont épuisés."
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		message = "Le fournisseur a refusé l'authentification."
	case status == http.StatusTooManyRequests || errors.Is(err, llm.ErrRateLimit):
		message = "Le fournisseur limite le débit. Réessayez dans un instant."
	}

	return map[string]any{"code": "upstream", "message": message, "status": status}
}
