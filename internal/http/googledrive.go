package http

import (
	"log/slog"
	"net/http"
	"strings"

	"github.com/bornholm/lightness/internal/adapter/storage/gdrive"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/internal/http/view"
	"github.com/pkg/errors"
)

// googleRedirectURL is the address to declare at Google. It comes from the
// configured base URL, never from the request.
func (s *Server) googleRedirectURL() string { return s.BaseURL + "/read-locations/google/callback" }

// googleAccount fills the card of a user, on the page of their locations for
// workspaces or on the one of their read-only locations. It is nil when there
// is nothing to show.
func (s *Server) googleAccount(r *http.Request, workspaces, usable bool) (*view.GoogleAccount, error) {
	if s.PersonalReads == nil || s.PersonalReads.Drive == nil {
		return nil, nil
	}
	drive := s.PersonalReads.Drive

	_, err := drive.Client(r.Context())
	if err != nil && !errors.Is(err, service.ErrGoogleDriveOff) {
		return nil, err
	}
	offered := err == nil

	access, err := drive.Access(r.Context(), PrincipalFrom(r.Context()).User.ID)
	if err != nil {
		return nil, err
	}

	// An account linked before can always be taken back.
	if !access.Linked && (!offered || !usable) {
		return nil, nil
	}

	return &view.GoogleAccount{Offered: offered && usable, Linked: access.Linked, Write: access.Write, Workspaces: workspaces}, nil
}

// googleMessage says a failure of Google Drive to a user, or "" for another.
func googleMessage(err error) string {
	var (
		reauth      *service.MCPReauthError
		unavailable *service.UnavailableError
	)

	switch {
	case errors.As(err, &reauth) && reauth.Server.ID == model.GoogleDriveServer:
		return "Google n'accepte plus l'autorisation de votre compte. Reliez-le de nouveau, dans « Stockage »."
	case errors.Is(err, port.ErrAccountNotLinked), errors.As(err, &unavailable) && unavailable.Reason == service.ReasonAccount:
		return "Cet emplacement est sur votre Google Drive. Autorisez lightness à y écrire, dans « Stockage »."
	case errors.Is(err, service.ErrGoogleDriveOff):
		return "Google Drive n'est pas configuré sur cette instance."
	case errors.Is(err, gdrive.ErrQuota):
		return "Google Drive refuse d'autres demandes pour l'instant. Réessayez plus tard."
	case errors.Is(err, port.ErrStorageFull):
		return "L'emplacement de stockage est plein. Libérez de la place, puis réessayez."
	default:
		return ""
	}
}

func (s *Server) handleGoogleLink(w http.ResponseWriter, r *http.Request) {
	principal := PrincipalFrom(r.Context())
	write := r.URL.Query().Get("write") == "1"

	require, fail := s.PersonalReads.Require, s.failMyRead
	if write {
		require, fail = s.PersonalReads.Storages.Require, s.failMyStorage
	}
	if err := require(r.Context(), principal); err != nil {
		fail(w, r, err)

		return
	}

	target, err := s.PersonalReads.Drive.Begin(r.Context(), principal, write, s.googleRedirectURL())
	if err != nil {
		s.audit(r, "google.link", "", "failed")
		fail(w, r, err)

		return
	}

	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *Server) handleGoogleCallback(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()

	// After a refusal, there is no code. The state is spent all the same.
	write, err := s.PersonalReads.Drive.Complete(r.Context(), PrincipalFrom(r.Context()), query.Get("state"), query.Get("code"), s.googleRedirectURL())

	// Back to where the user came from. One who only has workspaces has no
	// page for the read-only locations.
	page, linked := myReadsPage, "Compte Google relié. Créez maintenant un emplacement Google Drive."
	if write || !s.PersonalReads.Offered() {
		page, linked = myStoragesPage, "Compte Google relié. Vous pouvez créer un emplacement Google Drive pour vos workspaces."
	}

	switch answer := query.Get("error"); {
	case errors.Is(err, service.ErrAuthorizationFlow):
		s.audit(r, "google.link", "", "refused")
		flashRedirect(w, r, page, "danger", "Cette liaison n'a pas été demandée depuis cette session, ou elle a déjà servi. Recommencez depuis cette page.")
	case answer != "":
		slog.WarnContext(r.Context(), "google account link refused", slog.String("answer", answer))
		s.audit(r, "google.link", "", "failed")
		flashRedirect(w, r, page, "danger", "Google n'a pas donné l'accès demandé. Rien n'a changé.")
	case errors.Is(err, service.ErrGoogleDriveScope):
		s.audit(r, "google.link", "", "refused")
		flashRedirect(w, r, page, "danger", "Vous n'avez pas donné à lightness l'accès à votre Drive. Recommencez, et cochez la case correspondante sur la page de Google.")
	case err != nil:
		slog.WarnContext(r.Context(), "google account link failed", slog.Any("error", err))
		s.audit(r, "google.link", "", "failed")
		flashRedirect(w, r, page, "danger", "La liaison du compte a échoué. Réessayez.")
	default:
		s.audit(r, "google.link", "", "ok")
		flashRedirect(w, r, page, "ok", linked)
	}
}

func (s *Server) handleGoogleUnlink(w http.ResponseWriter, r *http.Request) {
	page := myReadsPage
	if r.PostFormValue("from") == "storages" {
		page = myStoragesPage
	}

	if err := s.PersonalReads.Drive.Unlink(r.Context(), PrincipalFrom(r.Context())); err != nil {
		s.pageError(w, r, err)

		return
	}

	s.audit(r, "google.unlink", "", "ok")
	flashRedirect(w, r, page, "ok", "Compte Google délié. L'index de vos documents Google Drive est supprimé. Vos fichiers restent dans votre Drive.")
}

// googleClient fills the card of the administrator.
func (s *Server) googleClient(r *http.Request) (*view.GoogleClient, error) {
	if s.PersonalReads == nil {
		return nil, nil
	}

	client, err := s.PersonalReads.Drive.Client(r.Context())
	if err != nil && !errors.Is(err, service.ErrGoogleDriveOff) {
		return nil, err
	}

	return &view.GoogleClient{
		ID: client.ID, SecretRef: client.SecretRef, RedirectURL: s.googleRedirectURL(),
		CanSeal: s.canSeal(r.Context()),
	}, nil
}

func (s *Server) handleGoogleClientSave(w http.ResponseWriter, r *http.Request) {
	drive := s.PersonalReads.Drive

	previous, err := drive.Client(r.Context())
	if err != nil && !errors.Is(err, service.ErrGoogleDriveOff) {
		s.pageError(w, r, err)

		return
	}

	id := strings.TrimSpace(r.PostFormValue("client_id"))
	ref, message := s.secretRef(r, "client_secret", "client_secret_ref", "Secret du client", previous.SecretRef)

	switch {
	case message != "":
	case id == "" || len(id) > 256 || strings.ContainsAny(id, " \t\r\n"):
		message = "Donnez l'identifiant du client OAuth, tel que Google l'affiche."
	case ref == "":
		message = "Donnez le secret du client OAuth."
	case id != previous.ID && ref == previous.SecretRef && strings.HasPrefix(ref, port.SealedRefPrefix):
		message = "Ce client est nouveau : saisissez aussi son secret."
	}
	if message != "" {
		flashRedirect(w, r, readLocationsPage, "danger", message)

		return
	}

	if err := drive.SaveClient(r.Context(), service.GoogleClient{ID: id, SecretRef: ref}); err != nil {
		s.pageError(w, r, err)

		return
	}

	s.audit(r, "google.client.save", "", "ok")
	flashRedirect(w, r, readLocationsPage, "ok", "Client Google enregistré. Les utilisateurs peuvent relier leur compte depuis « Mes emplacements en lecture ».")
}

func (s *Server) handleGoogleClientRemove(w http.ResponseWriter, r *http.Request) {
	if err := s.PersonalReads.Drive.RemoveClient(r.Context()); err != nil {
		s.pageError(w, r, err)

		return
	}

	s.audit(r, "google.client.delete", "", "ok")
	flashRedirect(w, r, readLocationsPage, "ok", "Google Drive est retiré. Les comptes sont déliés, et l'index de leurs documents est supprimé.")
}
