package http

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/bornholm/lightness/internal/adapter/storage"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/internal/http/view"
	"github.com/pkg/errors"
)

const readLocationsPage = "/admin/read-locations"

// readCheckTimeout bounds the check of a location, which lists all of it.
const readCheckTimeout = time.Minute

func (s *Server) mountReadLocations() {
	s.mux.Handle("GET /admin/read-locations", s.Admin(s.handleReadLocations))
	s.mux.Handle("POST /admin/read-locations", s.Admin(s.handleReadLocationSave))
	s.mux.Handle("POST /admin/read-locations/delete", s.Admin(s.handleReadLocationDelete))
	s.mux.Handle("POST /admin/read-locations/diagnose", s.Admin(s.handleReadLocationDiagnose))
	if s.PersonalReads != nil {
		s.mux.Handle("POST /admin/read-locations/google", s.Admin(s.handleGoogleClientSave))
		s.mux.Handle("POST /admin/read-locations/google/remove", s.Admin(s.handleGoogleClientRemove))
	}
}

// readKinds returns the connectors with the labels of a read-only location.
func (s *Server) readKinds() []storage.Kind {
	kinds := s.Storages.Kinds()

	for i, kind := range kinds {
		fields := append([]storage.Field(nil), kind.Fields...)
		for j := range fields {
			if fields[j].ReadLabel != "" {
				fields[j].Label = fields[j].ReadLabel
			}
		}
		kinds[i].Fields = fields
	}

	return kinds
}

func (s *Server) readKind(name string) (storage.Kind, bool) {
	for _, kind := range s.readKinds() {
		if kind.Name == name {
			return kind, true
		}
	}

	return storage.Kind{}, false
}

// instanceReadLocation returns a location of the instance. The one of a user is
// not there for an administrator.
func (s *Server) instanceReadLocation(ctx context.Context, id string) (*model.ReadLocation, error) {
	location, err := s.ReadLocations.GetReadLocation(ctx, id)
	if err == nil && location.Personal() {
		err = port.ErrNotFound
	}

	return location, errors.WithStack(err)
}

func (s *Server) handleReadLocations(w http.ResponseWriter, r *http.Request) {
	locations, err := s.ReadLocations.ListReadLocations(r.Context(), "")
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	storages, err := s.WorkspaceStore.ListStorages(r.Context())
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	data := view.ReadLocationsData{
		Page: s.Page(r, "Emplacements en lecture", "read-locations"), Locations: locations,
		Kinds: s.viewKinds(r, s.readKinds()), Storages: storages,
	}
	data.FlashKind, data.Flash = flash(r)
	if data.Google, err = s.googleClient(r); err != nil {
		s.pageError(w, r, err)

		return
	}

	// The connection of a storage location, to start a new one from. The page
	// says which secrets are kept, and never holds one.
	if from := r.URL.Query().Get("from"); from != "" {
		source, err := s.administeredStorage(r, from)
		if err != nil {
			s.pageError(w, r, err)

			return
		}

		data.From = &model.ReadLocation{Kind: source.Kind, Config: source.Config, SealedSecrets: source.SealedSecrets, Enabled: true}
		data.FromID, data.FromName = source.ID, source.Name
	}

	render(w, r, http.StatusOK, view.ReadLocations(data))
}

func (s *Server) handleReadLocationSave(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	location := &model.ReadLocation{Kind: r.PostFormValue("kind"), CreatedAt: now}

	if id := r.PostFormValue("id"); id != "" {
		existing, err := s.instanceReadLocation(r.Context(), id)
		if err != nil {
			s.pageError(w, r, err)

			return
		}

		location = existing
	} else if from := r.PostFormValue("from"); from != "" {
		source, err := s.administeredStorage(r, from)
		if err != nil {
			s.pageError(w, r, err)

			return
		}

		location.Kind, location.SealedSecrets = source.Kind, source.SealedSecrets
	}

	kind, ok := s.readKind(location.Kind)
	if !ok {
		flashRedirect(w, r, readLocationsPage, "danger", "Type de connecteur inconnu.")

		return
	}

	location.Name = strings.TrimSpace(r.PostFormValue("name"))
	location.Enabled = r.PostFormValue("enabled") == "true"
	location.UpdatedAt = now

	if location.Name == "" {
		flashRedirect(w, r, readLocationsPage, "danger", "L'emplacement n'a pas de nom.")

		return
	}

	config, sealed, message := s.connectorConfig(r, kind, location.SealedSecrets)
	if message != "" {
		flashRedirect(w, r, readLocationsPage, "danger", message)

		return
	}
	location.Config, location.SealedSecrets = config, sealed

	if err := s.ReadLocations.SaveReadLocation(r.Context(), location); err != nil {
		s.pageError(w, r, err)

		return
	}

	s.audit(r, "read_location.save", location.ID, "ok")
	flashRedirect(w, r, readLocationsPage, "ok", "Emplacement enregistré. Lancez le diagnostic pour le vérifier.")
}

func (s *Server) handleReadLocationDelete(w http.ResponseWriter, r *http.Request) {
	location, err := s.instanceReadLocation(r.Context(), r.PostFormValue("id"))
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	using, err := s.PluginObjects.UsingLocation(r.Context(), location.ID)
	if err != nil {
		s.pageError(w, r, err)

		return
	}
	if len(using) > 0 {
		names := make([]string, 0, len(using))
		for _, object := range using {
			names = append(names, "« "+object.Name+" »")
		}
		flashRedirect(w, r, readLocationsPage, "danger", "Cet emplacement sert encore à "+strings.Join(names, ", ")+". Désactivez-le plutôt.")

		return
	}

	if err := s.ReadLocations.DeleteReadLocation(r.Context(), location.ID); err != nil {
		s.pageError(w, r, err)

		return
	}

	s.audit(r, "read_location.delete", location.ID, "ok")
	flashRedirect(w, r, readLocationsPage, "ok", "Emplacement retiré. Ses fichiers n'ont pas été touchés.")
}

func (s *Server) handleReadLocationDiagnose(w http.ResponseWriter, r *http.Request) {
	location, err := s.instanceReadLocation(r.Context(), r.PostFormValue("id"))
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), readCheckTimeout)
	defer cancel()

	var check service.ReadCheck

	reader, err := s.Storages.OpenReader(ctx, location)
	if err == nil {
		check, err = service.CheckReader(ctx, reader)
	}

	if err != nil {
		s.audit(r, "read_location.diagnose", location.ID, "failed")

		cause := adminCause(err)
		if errors.Is(err, context.DeadlineExceeded) {
			cause = "l'emplacement n'a pas répondu à temps."
		}
		flashRedirect(w, r, readLocationsPage, "danger", "Diagnostic de « "+location.Name+" » en échec : "+cause)

		return
	}

	s.audit(r, "read_location.diagnose", location.ID, "ok")

	if check.Files == 0 {
		flashRedirect(w, r, readLocationsPage, "warn", "« "+location.Name+" » répond, mais ne contient aucun fichier.")

		return
	}

	if check.Partial {
		flashRedirect(w, r, readLocationsPage, "warn", partialCheck(location.Name, check))

		return
	}

	flashRedirect(w, r, readLocationsPage, "ok", "Diagnostic de « "+location.Name+" » réussi : "+view.FileCount(check.Files, check.Bytes)+". Rien n'a été écrit.")
}

// partialCheck says that a location works but was too long to list whole.
func partialCheck(name string, check service.ReadCheck) string {
	return "« " + name + " » répond, mais sa liste est trop longue pour le diagnostic : au moins " + view.FileCount(check.Files, check.Bytes) +
		". Les tâches de fond ont plus de temps, et ne lisent que les dossiers visés par leurs règles. Rien n'a été écrit."
}
