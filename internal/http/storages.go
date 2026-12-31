package http

import (
	"net/http"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/internal/http/view"
	"github.com/pkg/errors"
)

// The pages where a user keeps their own storage locations. Every handler
// goes through service.PersonalStorages, which checks the owner: a location
// of somebody else answers 404, like one that does not exist.
func (s *Server) mountPersonalStorages() {
	if s.PersonalStorages == nil {
		return
	}

	s.mux.Handle("GET /storages", s.Authenticated(s.handleMyStorages))
	s.mux.Handle("POST /storages", s.Authenticated(s.handleMyStorageSave))
	s.mux.Handle("POST /storages/delete", s.Authenticated(s.handleMyStorageDelete))
	s.mux.Handle("POST /storages/diagnose", s.Authenticated(s.handleMyStorageDiagnose))
	s.mux.Handle("POST /storages/toggle", s.Authenticated(s.handleMyStorageToggle))
}

const myStoragesPage = "/storages"

// personalMessage turns an error of the personal locations into a sentence.
// The second value is false for errors a user cannot act on. No message
// quotes what the user typed as a secret.
func personalMessage(err error) (string, bool) {
	if message := googleMessage(err); message != "" {
		return message, true
	}

	var (
		input     *service.StorageInputError
		forbidden *service.ForbiddenError
	)

	switch {
	case errors.As(err, &input):
		return input.Message, true
	case errors.As(err, &forbidden):
		return "Emplacements personnels non autorisés. " + forbidden.Message(), true
	case errors.Is(err, port.ErrNoEncryptionKey):
		return "Les emplacements personnels sont indisponibles : aucune clé de chiffrement n'est configurée sur l'instance.", true
	case errors.Is(err, port.ErrUnsealFailed):
		return "Les secrets de cet emplacement ne peuvent plus être lus. Saisissez-les de nouveau.", true
	case errors.Is(err, port.ErrLimitReached):
		return "Vous avez atteint la limite de 10 emplacements. Supprimez-en un pour en créer un autre.", true
	default:
		return "", false
	}
}

func (s *Server) handleMyStorages(w http.ResponseWriter, r *http.Request) {
	principal := PrincipalFrom(r.Context())

	locations, err := s.PersonalStorages.List(r.Context(), principal)
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	data := view.MyStoragesData{
		Page:      s.Page(r, "Mes emplacements", view.ActiveMyStorages),
		Locations: locations,
		Max:       model.MaxPersonalStorages,
	}

	data.Kinds = personalKindFields(s.PersonalStorages.Kinds)
	data.Reads = s.PersonalReads.Offered()

	switch err := s.PersonalStorages.Available(r.Context()); {
	case errors.Is(err, port.ErrNoEncryptionKey):
		data.Unavailable, _ = personalMessage(err)
	case err != nil:
		data.Unavailable = "Les emplacements personnels sont indisponibles : la clé de chiffrement de l'instance est mal configurée."
	}

	if decision := s.PersonalStorages.Allowed(principal); !decision.Allowed {
		data.Refused = "Emplacements personnels non autorisés. " + service.DecisionMessage(decision.Reason)
	}

	if data.Google, err = s.googleAccount(r, true, data.Unavailable == "" && data.Refused == ""); err != nil {
		s.pageError(w, r, err)

		return
	}

	data.FlashKind, data.Flash = flash(r)

	render(w, r, http.StatusOK, view.MyStorages(data))
}

// failMyStorage answers an error of the personal locations: a message for
// what the user can act on, a 404 for a location that is not theirs.
func (s *Server) failMyStorage(w http.ResponseWriter, r *http.Request, err error) {
	if message, ok := personalMessage(err); ok {
		flashRedirect(w, r, myStoragesPage, "danger", message)

		return
	}

	s.pageError(w, r, err)
}

func (s *Server) handleMyStorageSave(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)

		return
	}

	input := service.PersonalStorageInput{
		ID:      r.PostFormValue("id"),
		Kind:    r.PostFormValue("kind"),
		Name:    r.PostFormValue("name"),
		Enabled: r.PostFormValue("enabled") == "true",
		// Checked by default in the form of a new personal location.
		ReadableFiles: r.PostFormValue("readable_files") == "true",
	}

	input.Values, input.Secrets = personalConnection(r, s.PersonalStorages.Kinds)

	location, err := s.PersonalStorages.Save(r.Context(), PrincipalFrom(r.Context()), input)
	if err != nil {
		s.failMyStorage(w, r, err)

		return
	}

	s.audit(r, "storage.personal.save", location.ID, "ok")
	flashRedirect(w, r, myStoragesPage, "ok", "Emplacement « "+location.Name+" » enregistré. Lancez le diagnostic pour le vérifier.")
}

func (s *Server) handleMyStorageToggle(w http.ResponseWriter, r *http.Request) {
	enabled := r.PostFormValue("enabled") == "true"

	location, err := s.PersonalStorages.SetEnabled(r.Context(), PrincipalFrom(r.Context()), r.PostFormValue("id"), enabled)
	if err != nil {
		s.failMyStorage(w, r, err)

		return
	}

	s.audit(r, "storage.personal.save", location.ID, "ok")

	if enabled {
		flashRedirect(w, r, myStoragesPage, "ok", "Emplacement « "+location.Name+" » activé.")

		return
	}

	flashRedirect(w, r, myStoragesPage, "ok", "Emplacement « "+location.Name+" » désactivé. Ses workspaces sont fermés jusqu'à sa réactivation.")
}

func (s *Server) handleMyStorageDelete(w http.ResponseWriter, r *http.Request) {
	location, err := s.PersonalStorages.Delete(r.Context(), PrincipalFrom(r.Context()), r.PostFormValue("id"))

	switch {
	case errors.Is(err, port.ErrConflict):
		flashRedirect(w, r, myStoragesPage, "danger", "Des workspaces vivent encore sur cet emplacement. Supprimez-les ou désactivez l'emplacement.")
	case err != nil:
		s.failMyStorage(w, r, err)
	default:
		s.audit(r, "storage.personal.delete", location.ID, "ok")
		flashRedirect(w, r, myStoragesPage, "ok", "Emplacement « "+location.Name+" » supprimé. Son contenu n'a pas été touché.")
	}
}

func (s *Server) handleMyStorageDiagnose(w http.ResponseWriter, r *http.Request) {
	location, err := s.PersonalStorages.Diagnose(r.Context(), PrincipalFrom(r.Context()), r.PostFormValue("id"))
	if location == nil {
		s.failMyStorage(w, r, err)

		return
	}

	if err != nil {
		s.audit(r, "storage.personal.diagnose", location.ID, "failed")

		if message, ok := personalMessage(err); ok {
			flashRedirect(w, r, myStoragesPage, "danger", message)

			return
		}

		// The cause names the step and the host, which the user needs.
		// Connectors keep the credentials out of their errors.
		flashRedirect(w, r, myStoragesPage, "danger", "Diagnostic de « "+location.Name+" » en échec : "+err.Error())

		return
	}

	s.audit(r, "storage.personal.diagnose", location.ID, "ok")
	flashRedirect(w, r, myStoragesPage, "ok", "Diagnostic de « "+location.Name+" » réussi : écriture, publication, lecture et suppression.")
}
