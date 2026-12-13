package http

import (
	"io"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"strconv"

	"github.com/pkg/errors"

	"github.com/bornholm/lightness/internal/core/port"
)

// PreviewCSP is the policy of every answer of the preview. The page runs
// without origin, so it reads no cookie and reaches no document of the
// application; its scripts reach no network and it submits no form. It
// carries no frame-ancestors: its parent is the frame of an extension, which
// has no origin, and no value of that directive accepts such a parent. Any
// page that holds the address may therefore frame it, and gets nothing from
// it: the token in the address is the credential.
const PreviewCSP = "sandbox allow-scripts; default-src 'self' 'unsafe-inline' data: blob:; connect-src 'none'; form-action 'none'"

func (s *Server) mountPreview() {
	s.mux.Handle("POST /api/workspaces/{id}/preview", s.Authenticated(s.handlePreviewToken))
	// No session here: the frame that loads a preview has no origin and
	// sends no cookie. The token is the credential, and the rights of its
	// holder are checked again on every request.
	s.mux.HandleFunc("GET /preview/{token}/{path...}", s.handlePreviewFile)
	// What the pattern above does not match is refused under the same
	// headers.
	s.mux.HandleFunc("GET /preview/", s.handlePreviewFile)
}

func (s *Server) handlePreviewToken(w http.ResponseWriter, r *http.Request) {
	if s.Previews == nil {
		http.NotFound(w, r)

		return
	}

	grant, err := s.Previews.Issue(r.Context(), PrincipalFrom(r.Context()), r.PathValue("id"))
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	WriteJSON(w, http.StatusCreated, map[string]any{
		"token":      grant.Token,
		"base":       "/preview/" + grant.Token + "/",
		"expires_at": grant.ExpiresAt.UTC().Format("2006-01-02T15:04:05Z"),
	})
}

// previewType is the content type of a file of the preview, by its suffix.
func previewType(name string) string {
	ext := path.Ext(name)
	if ext == ".htm" {
		ext = ".html"
	}

	if contentType, known := extensionTypes[ext]; known {
		return contentType
	}

	if contentType := mime.TypeByExtension(ext); contentType != "" {
		return contentType
	}

	return "application/octet-stream"
}

func (s *Server) handlePreviewFile(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", PreviewCSP)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")

	if s.Previews == nil {
		http.NotFound(w, r)

		return
	}

	file, err := s.Previews.Open(r.Context(), r.PathValue("token"), r.PathValue("path"))
	if err != nil {
		// The address holds the token: it is never logged.
		if !errors.Is(err, port.ErrNotFound) {
			slog.ErrorContext(r.Context(), "preview failed", slog.Any("error", err))
		}

		http.NotFound(w, r)

		return
	}
	defer func() { _ = file.Content.Close() }()

	h.Set("Content-Type", previewType(file.Path))
	h.Set("Content-Length", strconv.FormatInt(file.Size, 10))
	// The page has no origin: its module scripts and fonts are cross-origin
	// requests to their own files.
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Cross-Origin-Resource-Policy", "cross-origin")

	if _, err := io.Copy(w, file.Content); err != nil {
		slog.WarnContext(r.Context(), "preview interrupted", slog.String("error", err.Error()))
	}
}
