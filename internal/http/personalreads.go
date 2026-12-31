package http

import (
	"context"
	"net/http"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/internal/http/view"
	"github.com/pkg/errors"
)

const myReadsPage = "/read-locations"

// The pages where a user keeps their own read-only locations. They exist once
// a plugin lets users make objects of their own.
func (s *Server) mountPersonalReads() {
	if s.PersonalReads == nil {
		return
	}

	handle := func(pattern string, next http.HandlerFunc) {
		s.mux.Handle(pattern, s.Authenticated(func(w http.ResponseWriter, r *http.Request) {
			if !s.PersonalReads.Offered() {
				s.pageError(w, r, errors.WithStack(port.ErrNotFound))

				return
			}
			next(w, r)
		}))
	}

	handle("GET /read-locations", s.handleMyReads)
	handle("POST /read-locations", s.handleMyReadSave)
	handle("POST /read-locations/delete", s.handleMyReadDelete)
	handle("POST /read-locations/diagnose", s.handleMyReadDiagnose)

	// The Google account also serves the workspaces, plugins or not. Linking is
	// a link, as for the MCP accounts: a form may only post to this site.
	s.mux.Handle("GET /read-locations/google/link", s.Authenticated(s.handleGoogleLink))
	s.mux.Handle("GET /read-locations/google/callback", s.Authenticated(s.handleGoogleCallback))
	s.mux.Handle("POST /read-locations/google/unlink", s.Authenticated(s.handleGoogleUnlink))
}

// personalKindFields turns the kinds a user may pick into what the forms draw.
func personalKindFields(kinds []service.StorageKind) []view.StorageKind {
	out := make([]view.StorageKind, 0, len(kinds))
	for _, kind := range kinds {
		fields := make([]view.StorageField, 0, len(kind.Fields))
		for _, f := range kind.Fields {
			fields = append(fields, view.StorageField{Key: f.Key, Label: f.Label, Secret: f.Secret, Required: f.Required})
		}
		out = append(out, view.StorageKind{Name: kind.Name, Fields: fields, Account: kind.Account})
	}

	return out
}

// personalConnection reads the settings and the secrets of a form. The service
// knows the kind of an existing location: the fields of every kind are read.
func personalConnection(r *http.Request, kinds []service.StorageKind) (values, secrets map[string]string) {
	values, secrets = map[string]string{}, map[string]string{}
	for _, kind := range kinds {
		for _, field := range kind.Fields {
			if field.Secret {
				if value := r.PostFormValue("secret_" + field.Key); value != "" {
					secrets[field.Key] = value
				}

				continue
			}
			if value := r.PostFormValue("config_" + field.Key); value != "" {
				values[field.Key] = value
			}
		}
	}

	return values, secrets
}

func (s *Server) handleMyReads(w http.ResponseWriter, r *http.Request) {
	principal := PrincipalFrom(r.Context())

	locations, err := s.PersonalReads.List(r.Context(), principal)
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	storages, err := s.PersonalStorages.List(r.Context(), principal)
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	data := view.MyReadsData{
		Page: s.Page(r, "Mes emplacements en lecture", view.ActiveMyReads), Locations: locations,
		Kinds: personalKindFields(s.PersonalReads.Kinds), Max: model.MaxPersonalReadLocations, Storages: storages,
	}

	if err := s.PersonalReads.Require(r.Context(), principal); err != nil {
		message, ok := readMessage(err)
		if !ok {
			message = "Ces emplacements sont indisponibles : la clé de chiffrement de l'instance est mal configurée."
		}
		data.Refused = message
	}

	if data.Google, err = s.googleAccount(r, false, data.Refused == ""); err != nil {
		s.pageError(w, r, err)

		return
	}

	if from := r.URL.Query().Get("from"); from != "" {
		// A stale link gives the page without the connection.
		if data.From, err = s.PersonalStorages.Get(r.Context(), principal, from); err != nil && !errors.Is(err, port.ErrNotFound) {
			s.pageError(w, r, err)

			return
		}
	}

	data.FlashKind, data.Flash = flash(r)
	render(w, r, http.StatusOK, view.MyReads(data))
}

// readMessage is personalMessage with the words of a read-only location.
func readMessage(err error) (string, bool) {
	if message := googleMessage(err); message != "" {
		return message, true
	}

	var forbidden *service.ForbiddenError
	if errors.As(err, &forbidden) {
		return "Votre rôle ne permet pas d'avoir des emplacements en lecture. " + forbidden.Message(), true
	}

	return personalMessage(err)
}

func (s *Server) failMyRead(w http.ResponseWriter, r *http.Request, err error) {
	if message, ok := readMessage(err); ok {
		flashRedirect(w, r, myReadsPage, "danger", message)

		return
	}

	s.pageError(w, r, err)
}

func (s *Server) handleMyReadSave(w http.ResponseWriter, r *http.Request) {
	values, secrets := personalConnection(r, s.PersonalReads.Kinds)

	location, err := s.PersonalReads.Save(r.Context(), PrincipalFrom(r.Context()), service.PersonalReadInput{
		ID: r.PostFormValue("id"), Kind: r.PostFormValue("kind"), From: r.PostFormValue("from"),
		Name: r.PostFormValue("name"), Enabled: r.PostFormValue("enabled") == "true", Values: values, Secrets: secrets,
	})
	if err != nil {
		s.failMyRead(w, r, err)

		return
	}

	s.audit(r, "read_location.personal.save", location.ID, "ok")
	flashRedirect(w, r, myReadsPage, "ok", "Emplacement « "+location.Name+" » enregistré. Lancez le diagnostic pour le vérifier.")
}

func (s *Server) handleMyReadDelete(w http.ResponseWriter, r *http.Request) {
	location, err := s.PersonalReads.Delete(r.Context(), PrincipalFrom(r.Context()), r.PostFormValue("id"))

	switch {
	case errors.Is(err, port.ErrConflict):
		flashRedirect(w, r, myReadsPage, "danger", "« "+location.Name+" » sert encore à l'un de vos objets. Retirez-le d'abord de celui-ci, ou désactivez l'emplacement.")
	case err != nil:
		s.failMyRead(w, r, err)
	default:
		s.audit(r, "read_location.personal.delete", location.ID, "ok")
		flashRedirect(w, r, myReadsPage, "ok", "Emplacement « "+location.Name+" » supprimé. Ses fichiers n'ont pas été touchés.")
	}
}

func (s *Server) handleMyReadDiagnose(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), readCheckTimeout)
	defer cancel()

	location, check, err := s.PersonalReads.Diagnose(ctx, PrincipalFrom(r.Context()), r.PostFormValue("id"))
	if location == nil {
		s.failMyRead(w, r, err)

		return
	}

	if err != nil {
		s.audit(r, "read_location.personal.diagnose", location.ID, "failed")

		// Connectors keep the credentials out of their errors.
		cause, ok := readMessage(err)
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			cause = "l'emplacement n'a pas répondu à temps."
		case !ok:
			cause = err.Error()
		}
		flashRedirect(w, r, myReadsPage, "danger", "Diagnostic de « "+location.Name+" » en échec : "+cause)

		return
	}

	s.audit(r, "read_location.personal.diagnose", location.ID, "ok")

	if check.Files == 0 {
		flashRedirect(w, r, myReadsPage, "warn", "« "+location.Name+" » répond, mais ne contient aucun fichier.")

		return
	}

	if check.Partial {
		flashRedirect(w, r, myReadsPage, "warn", partialCheck(location.Name, check))

		return
	}

	flashRedirect(w, r, myReadsPage, "ok", "Diagnostic de « "+location.Name+" » réussi : "+view.FileCount(check.Files, check.Bytes)+". Rien n'a été écrit.")
}
