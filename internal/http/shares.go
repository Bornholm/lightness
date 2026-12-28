package http

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/pkg/errors"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/internal/http/view"
)

// maxShownText is the largest text file the public page shows. A larger one is
// only offered for download.
const maxShownText = 1 << 20

// sharePDFCSP lets the reader of the browser show a PDF in the page of the
// share. That reader does not start in a sandbox.
const sharePDFCSP = "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'self'"

func (s *Server) mountShares() {
	if s.Shares == nil {
		return
	}

	s.mux.Handle("GET /api/workspaces/{id}/shares", s.Authenticated(s.handleShareOptions))
	s.mux.Handle("POST /api/workspaces/{id}/shares", s.Authenticated(s.handleShareCreate))
	s.mux.Handle("GET /shares", s.Authenticated(s.handleMyShares))
	s.mux.Handle("POST /shares/delete", s.Authenticated(s.handleMyShareRevoke))
	s.mux.Handle("GET /admin/shares", s.Admin(s.handleShares))
	s.mux.Handle("POST /admin/shares/delete", s.Admin(s.handleShareRevoke))
	// No session here: the token is the credential, and the rights of the owner
	// are checked again on every request.
	s.mux.HandleFunc("GET /s/{token}", s.handleShare)
	s.mux.HandleFunc("GET /s/{token}/file", s.handleShareFile)
}

type sharingJSON struct {
	Conversation bool `json:"conversation"`
	File         bool `json:"file"`
}

// sharing tells a tab which buttons to show. The server decides again when a
// link is made.
func (s *Server) sharing(r *http.Request, workspace *model.Workspace) sharingJSON {
	principal := PrincipalFrom(r.Context())

	return sharingJSON{
		Conversation: s.Shares.Allowed(principal, workspace, model.ShareConversation),
		File:         s.Shares.Allowed(principal, workspace, model.ShareFile),
	}
}

func (s *Server) handleShareOptions(w http.ResponseWriter, r *http.Request) {
	options, err := s.Shares.Options(r.Context(), PrincipalFrom(r.Context()), r.PathValue("id"))
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	restricted := options.Restricted
	if restricted == nil {
		restricted = []string{}
	}

	WriteJSON(w, http.StatusOK, map[string]any{
		"max_days": options.MaxDays, "default_days": min(model.DefaultShareDays, options.MaxDays), "restricted": restricted,
	})
}

func (s *Server) handleShareCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Kind  model.ShareKind `json:"kind"`
		Path  string          `json:"path"`
		Title string          `json:"title"`
		Days  int             `json:"days"`
	}
	if err := DecodeJSON(w, r, 16<<10, &req); err != nil {
		s.WriteError(w, r, err)

		return
	}

	share, err := s.Shares.Create(r.Context(), PrincipalFrom(r.Context()), r.PathValue("id"), service.ShareRequest{
		Kind: req.Kind, Path: req.Path, Title: req.Title, Days: req.Days,
	})
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	s.auditShare(r, "share.create", share)
	WriteJSON(w, http.StatusCreated, map[string]any{
		"url": s.shareURL(share), "expires_at": share.ExpiresAt.UTC().Format(time.RFC3339),
	})
}

func (s *Server) shareURL(share *model.Share) string {
	return strings.TrimRight(s.BaseURL, "/") + "/s/" + share.Token
}

// auditShare writes the identifier of a share, never its address nor its
// title.
func (s *Server) auditShare(r *http.Request, action string, share *model.Share) {
	_ = s.Audit.AppendAudit(r.Context(), &model.AuditEntry{
		Actor: PrincipalFrom(r.Context()).User.ID, WorkspaceID: share.WorkspaceID, Action: action,
		Target: string(share.Kind) + ":" + share.ID, Decision: "allowed", Status: "ok", StartedAt: s.Access.Clock(),
	})
}

func (s *Server) handleMyShares(w http.ResponseWriter, r *http.Request) {
	shares, err := s.Shares.List(r.Context(), PrincipalFrom(r.Context()))
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	data := view.SharesData{Page: s.Page(r, "Mes partages", view.ActiveMyShares)}
	data.FlashKind, data.Flash = flash(r)

	principal := PrincipalFrom(r.Context())
	for i := range shares {
		data.Shares = append(data.Shares, view.ShareRow{
			Share: shares[i], URL: s.shareURL(&shares[i]), Closed: !s.Shares.Allowed(principal, nil, shares[i].Kind),
		})
	}

	render(w, r, http.StatusOK, view.MyShares(data))
}

func (s *Server) handleShares(w http.ResponseWriter, r *http.Request) {
	shares, err := s.Shares.ListAll(r.Context())
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	users, err := s.Access.Users(r.Context())
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	names := make(map[string]string, len(users))
	for _, u := range users {
		names[u.User.ID] = u.User.DisplayName
	}

	// The administrator closes a link and does not get its address.
	data := view.SharesData{Page: s.Page(r, "Partages publics", "shares")}
	data.FlashKind, data.Flash = flash(r)
	for _, share := range shares {
		data.Shares = append(data.Shares, view.ShareRow{Share: share, Owner: names[share.OwnerID]})
	}

	render(w, r, http.StatusOK, view.Shares(data))
}

func (s *Server) handleMyShareRevoke(w http.ResponseWriter, r *http.Request) {
	share, err := s.Shares.Revoke(r.Context(), PrincipalFrom(r.Context()), r.PostFormValue("id"))
	s.revoked(w, r, "/shares", share, err)
}

func (s *Server) handleShareRevoke(w http.ResponseWriter, r *http.Request) {
	share, err := s.Shares.RevokeAny(r.Context(), r.PostFormValue("id"))
	s.revoked(w, r, "/admin/shares", share, err)
}

func (s *Server) revoked(w http.ResponseWriter, r *http.Request, target string, share *model.Share, err error) {
	if errors.Is(err, port.ErrNotFound) {
		flashRedirect(w, r, target, "warn", "Ce partage n'existe plus.")

		return
	}
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	s.auditShare(r, "share.revoke", share)
	flashRedirect(w, r, target, "ok", "Lien révoqué. Il ne s'ouvre plus.")
}

// openShare finds the share of a request and answers when there is none. The
// address holds the token: it is never logged.
func (s *Server) openShare(w http.ResponseWriter, r *http.Request) (*model.Share, []byte, bool) {
	h := w.Header()
	h.Set("X-Robots-Tag", "noindex, nofollow, noarchive")
	h.Set("Cache-Control", "no-store")

	share, data, err := s.Shares.Open(r.Context(), r.PathValue("token"))
	if errors.Is(err, port.ErrNotFound) {
		render(w, r, http.StatusNotFound, view.ShareGone())

		return nil, nil, false
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "share failed", slog.Any("error", err))
		http.Error(w, "internal error", http.StatusInternalServerError)

		return nil, nil, false
	}

	return share, data, true
}

func (s *Server) handleShare(w http.ResponseWriter, r *http.Request) {
	share, data, ok := s.openShare(w, r)
	if !ok {
		return
	}

	page := view.SharedData{Title: share.Title, Kind: share.Kind, Size: share.Size, CreatedAt: share.CreatedAt, ExpiresAt: share.ExpiresAt}

	if share.Kind == model.ShareConversation {
		if err := json.Unmarshal(data, &page.Messages); err != nil {
			slog.ErrorContext(r.Context(), "unreadable shared conversation", slog.String("share", share.ID), slog.Any("error", err))
			http.Error(w, "internal error", http.StatusInternalServerError)

			return
		}
		page.Show = view.ShowMessages
	} else {
		page.File = "/s/" + share.Token + "/file"
		page.Show = shownAs(share.Title, data)
		if page.Show == view.ShowMarkdown || page.Show == view.ShowText {
			page.Text = string(data)
		}
	}

	render(w, r, http.StatusOK, view.Shared(page))
}

// shownAs tells how the public page shows a file.
func shownAs(name string, data []byte) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".svg":
		return view.ShowImage
	case ".html", ".htm":
		return view.ShowHTML
	case ".pdf":
		return view.ShowPDF
	}

	if len(data) > maxShownText || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return view.ShowNothing
	}
	if ext := strings.ToLower(path.Ext(name)); ext == ".md" || ext == ".markdown" {
		return view.ShowMarkdown
	}

	return view.ShowText
}

// handleShareFile answers the bytes of a shared file, for the page to show or
// for a download. What a browser would run has no origin, as in the preview.
func (s *Server) handleShareFile(w http.ResponseWriter, r *http.Request) {
	share, data, ok := s.openShare(w, r)
	if !ok {
		return
	}
	if share.Kind != model.ShareFile {
		render(w, r, http.StatusNotFound, view.ShareGone())

		return
	}

	contentType, csp, inline := "application/octet-stream", PreviewCSP, false
	if !r.URL.Query().Has("download") {
		switch shownAs(share.Title, data) {
		case view.ShowImage, view.ShowHTML:
			contentType, inline = previewType(strings.ToLower(share.Title)), true
		case view.ShowPDF:
			contentType, csp, inline = "application/pdf", sharePDFCSP, true
		}
	}

	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("Content-Security-Policy", csp)
	h.Set("Content-Length", strconv.Itoa(len(data)))
	if !inline {
		h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": share.Title}))
	}
	_, _ = w.Write(data)
}
