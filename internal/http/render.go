package http

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/pkg/errors"

	"github.com/bornholm/lightness/internal/adapter/gotenberg"
	"github.com/bornholm/lightness/internal/core/service"
)

func (s *Server) mountRender() {
	s.mux.Handle("POST /api/workspaces/{id}/render", s.Authenticated(s.handleRender))
}

// handleRender answers the bytes of a screenshot or of a PDF of a
// published page. The tab writes them in the workspace itself, like any
// write of the extension that asked.
func (s *Server) handleRender(w http.ResponseWriter, r *http.Request) {
	var req service.RenderRequest
	if err := DecodeJSON(w, r, 4<<10, &req); err != nil {
		s.WriteError(w, r, err)

		return
	}

	result, err := s.Renders.Render(r.Context(), PrincipalFrom(r.Context()), r.PathValue("id"), req)
	if err != nil {
		s.writeRenderError(w, r, err)

		return
	}

	h := w.Header()
	h.Set("Content-Type", result.MediaType)
	h.Set("Content-Length", strconv.Itoa(len(result.Data)))
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(result.Data)
}

// writeRenderError says what went wrong in words an agent can act on. The
// messages of the service name no token and no address.
func (s *Server) writeRenderError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, service.ErrRenderUnavailable):
		writeAPIError(w, http.StatusServiceUnavailable, apiError{Code: "render_unavailable", Message: "Aucun service de rendu n'est configuré sur cette instance."})
	case errors.Is(err, service.ErrRenderBusy):
		writeAPIError(w, http.StatusTooManyRequests, apiError{Code: "render_busy", Message: fmt.Sprintf("%d rendus sont déjà en cours pour vous. Attendez qu'ils finissent.", service.MaxRendersPerUser)})
	case errors.Is(err, service.ErrRenderInvalid):
		writeAPIError(w, http.StatusBadRequest, apiError{Code: "invalid", Message: err.Error()})
	case errors.Is(err, service.ErrNotPublished):
		writeAPIError(w, http.StatusNotFound, apiError{Code: "not_published", Message: err.Error()})
	case errors.Is(err, gotenberg.ErrRender):
		slog.WarnContext(r.Context(), "rendering failed", slog.String("error", err.Error()))
		writeAPIError(w, http.StatusBadGateway, apiError{Code: "render_failed", Message: "Le service de rendu n'a pas pu charger la page : " + err.Error()})
	case errors.Is(err, context.DeadlineExceeded):
		writeAPIError(w, http.StatusGatewayTimeout, apiError{Code: "render_timeout", Message: "Le rendu a pris trop de temps."})
	default:
		s.WriteError(w, r, err)
	}
}
