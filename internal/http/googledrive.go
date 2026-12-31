package http

import (
	"log/slog"
	"net/http"
	"strings"

	"github.com/bornholm/lightness/internal/adapter/storage/gdrive"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/internal/http/view"
	"github.com/pkg/errors"
)

// googleRedirectURL is the address to declare at Google. It comes from the
// configured base URL, never from the request.
func (s *Server) googleRedirectURL() string { return s.BaseURL + "/read-locations/google/callback" }

// googleState tells whether the instance offers Google Drive, and whether the
// user linked an account.
func (s *Server) googleState(r *http.Request, principal *service.Principal) (offered, linked bool, err error) {
	switch _, err := s.PersonalReads.Drive.Client(r.Context()); {
	case errors.Is(err, service.ErrGoogleDriveOff):
		return false, false, nil
	case err != nil:
		return false, false, err
	}

	linked, err = s.PersonalReads.Drive.Linked(r.Context(), principal.User.ID)

	return true, linked, err
}

// googleMessage says a failure of Google Drive to a user, or "" for another.
func googleMessage(err error) string {
	var reauth *service.MCPReauthError

	switch {
	case errors.As(err, &reauth):
		return "Google n'accepte plus l'autorisation de votre compte. Reliez-le de nouveau."
	case errors.Is(err, service.ErrGoogleDriveOff):
		return "Google Drive n'est pas configuré sur cette instance."
	case errors.Is(err, gdrive.ErrQuota):
		return "Google Drive refuse d'autres demandes pour l'instant. Réessayez plus tard."
	default:
		return ""
	}
}

func (s *Server) handleGoogleLink(w http.ResponseWriter, r *http.Request) {
	principal := PrincipalFrom(r.Context())

	if err := s.PersonalReads.Require(r.Context(), principal); err != nil {
		s.failMyRead(w, r, err)

		return
	}

	target, err := s.PersonalReads.Drive.Begin(r.Context(), principal, s.googleRedirectURL())
	if err != nil {
		s.audit(r, "google.link", "", "failed")
		s.failMyRead(w, r, err)

		return
	}

	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *Server) handleGoogleCallback(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()

	// After a refusal, there is no code. The state is spent all the same.
	err := s.PersonalReads.Drive.Complete(r.Context(), PrincipalFrom(r.Context()), query.Get("state"), query.Get("code"), s.googleRedirectURL())

	switch answer := query.Get("error"); {
	case errors.Is(err, service.ErrAuthorizationFlow):
		s.audit(r, "google.link", "", "refused")
		flashRedirect(w, r, myReadsPage, "danger", "Cette liaison n'a pas été demandée depuis cette session, ou elle a déjà servi. Recommencez depuis cette page.")
	case answer != "":
		slog.WarnContext(r.Context(), "google account link refused", slog.String("answer", answer))
		s.audit(r, "google.link", "", "failed")
		flashRedirect(w, r, myReadsPage, "danger", "Google n'a pas donné l'accès à votre Drive. Votre compte n'est pas relié.")
	case errors.Is(err, service.ErrGoogleDriveScope):
		s.audit(r, "google.link", "", "refused")
		flashRedirect(w, r, myReadsPage, "danger", "Vous n'avez pas donné à lightness le droit de lire votre Drive. Recommencez, et cochez la case correspondante sur la page de Google.")
	case err != nil:
		slog.WarnContext(r.Context(), "google account link failed", slog.Any("error", err))
		s.audit(r, "google.link", "", "failed")
		flashRedirect(w, r, myReadsPage, "danger", "La liaison du compte a échoué. Réessayez.")
	default:
		s.audit(r, "google.link", "", "ok")
		flashRedirect(w, r, myReadsPage, "ok", "Compte Google relié. Créez maintenant un emplacement Google Drive.")
	}
}

func (s *Server) handleGoogleUnlink(w http.ResponseWriter, r *http.Request) {
	if err := s.PersonalReads.Drive.Unlink(r.Context(), PrincipalFrom(r.Context())); err != nil {
		s.pageError(w, r, err)

		return
	}

	s.audit(r, "google.unlink", "", "ok")
	flashRedirect(w, r, myReadsPage, "ok", "Compte Google délié. Vos emplacements Google Drive et l'index de leurs documents sont supprimés.")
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
