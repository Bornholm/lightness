package http

import (
	"net/http"
	"strings"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/internal/http/view"
	"github.com/pkg/errors"
)

// The pages of the knowledge bases. A person keeps their own under
// /knowledge, an administrator the administered ones under /admin/knowledge.
// Every handler goes through service.Knowledge, which checks the owner: a
// base of somebody else answers 404, like one that does not exist.
func (s *Server) mountKnowledge() {
	if s.Knowledge == nil {
		return
	}

	s.mux.Handle("GET /knowledge", s.Authenticated(s.handleKnowledgeList(false)))
	s.mux.Handle("POST /knowledge", s.Authenticated(s.handleKnowledgeSave(false)))
	s.mux.Handle("GET /knowledge/{id}", s.Authenticated(s.handleKnowledgeBase(false)))
	s.mux.Handle("POST /knowledge/{id}/delete", s.Authenticated(s.handleKnowledgeDelete(false)))
	s.mux.Handle("POST /knowledge/{id}/documents/delete", s.Authenticated(s.handleKnowledgeDocumentDelete(false)))
	s.mux.Handle("POST /knowledge/{id}/sources", s.Authenticated(s.handleKnowledgeSourceAdd(false)))
	s.mux.Handle("POST /knowledge/{id}/sources/sync", s.Authenticated(s.handleKnowledgeSourceSync(false)))
	s.mux.Handle("POST /knowledge/{id}/sources/delete", s.Authenticated(s.handleKnowledgeSourceDelete(false)))

	s.mux.Handle("GET /admin/knowledge", s.Admin(s.handleKnowledgeList(true)))
	s.mux.Handle("POST /admin/knowledge", s.Admin(s.handleKnowledgeSave(true)))
	s.mux.Handle("GET /admin/knowledge/{id}", s.Admin(s.handleKnowledgeBase(true)))
	s.mux.Handle("POST /admin/knowledge/{id}/delete", s.Admin(s.handleKnowledgeDelete(true)))
	s.mux.Handle("POST /admin/knowledge/{id}/documents/delete", s.Admin(s.handleKnowledgeDocumentDelete(true)))
	s.mux.Handle("POST /admin/knowledge/{id}/sources", s.Admin(s.handleKnowledgeSourceAdd(true)))
	s.mux.Handle("POST /admin/knowledge/{id}/sources/sync", s.Admin(s.handleKnowledgeSourceSync(true)))
	s.mux.Handle("POST /admin/knowledge/{id}/sources/delete", s.Admin(s.handleKnowledgeSourceDelete(true)))

	s.mux.Handle("PUT /api/knowledge/bases/{id}/files", s.Authenticated(s.handleKnowledgeUpload))
}

func knowledgePrefix(managed bool) string {
	if managed {
		return "/admin/knowledge"
	}

	return "/knowledge"
}

func knowledgeActive(managed bool) string {
	if managed {
		return "knowledge"
	}

	return view.ActiveMyKnowledge
}

// knowledgeMessage turns an error of the knowledge bases into a sentence.
// The second value is false for errors a person cannot act on.
func knowledgeMessage(err error) (string, bool) {
	var (
		input       *service.KnowledgeInputError
		forbidden   *service.ForbiddenError
		unavailable *service.UnavailableError
	)

	switch {
	case errors.As(err, &input):
		return input.Message, true
	case errors.As(err, &forbidden):
		return "Action non autorisée. " + forbidden.Message(), true
	case errors.Is(err, service.ErrKnowledgeUnavailable):
		return "Les bases de connaissances sont indisponibles sur cette instance.", true
	case errors.As(err, &unavailable):
		return "L'emplacement des fichiers de la base n'est pas disponible (" + unavailable.Reason + ").", true
	default:
		return "", false
	}
}

// knowledgeBase returns the base of the request: a base of the person, or
// an administered base to an administrator.
func (s *Server) knowledgeBase(r *http.Request, managed bool) (*model.KnowledgeBase, error) {
	principal := PrincipalFrom(r.Context())

	if managed {
		return s.Knowledge.AdminBase(r.Context(), principal, r.PathValue("id"))
	}

	return s.Knowledge.PersonalBase(r.Context(), principal, r.PathValue("id"))
}

func (s *Server) failKnowledge(w http.ResponseWriter, r *http.Request, target string, err error) {
	if message, ok := knowledgeMessage(err); ok {
		flashRedirect(w, r, target, "danger", message)

		return
	}

	s.pageError(w, r, err)
}

// knowledgeLocations returns where the files of a new base may go.
func (s *Server) knowledgeLocations(r *http.Request, managed bool) ([]model.StorageLocation, error) {
	principal := PrincipalFrom(r.Context())

	var (
		locations []model.StorageLocation
		err       error
	)

	if managed {
		locations, err = s.WorkspaceStore.ListStorages(r.Context())
	} else {
		if !principal.Policies.Evaluate(model.ResourceStorage, model.PersonalStorages, nil).Allowed {
			return nil, nil
		}

		locations, err = s.WorkspaceStore.ListUserStorages(r.Context(), principal.User.ID)
	}
	if err != nil {
		return nil, errors.WithStack(err)
	}

	enabled := locations[:0]
	for _, location := range locations {
		if location.Enabled {
			enabled = append(enabled, location)
		}
	}

	return enabled, nil
}

func (s *Server) storageName(r *http.Request, id string) string {
	if id == "" {
		return ""
	}

	location, err := s.WorkspaceStore.GetStorage(r.Context(), id)
	if err != nil {
		return "emplacement retiré"
	}

	return location.Name
}

func (s *Server) handleKnowledgeList(managed bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal := PrincipalFrom(r.Context())

		var (
			bases []model.KnowledgeBase
			err   error
		)

		if managed {
			bases, err = s.Knowledge.ListAdmin(r.Context())
		} else {
			bases, err = s.Knowledge.ListPersonal(r.Context(), principal)
		}
		if err != nil {
			s.pageError(w, r, err)

			return
		}

		title := "Mes bases de connaissances"
		if managed {
			title = "Bases de connaissances"
		}

		data := view.KnowledgeListData{
			Page:    s.Page(r, title, knowledgeActive(managed)),
			Managed: managed,
			Prefix:  knowledgePrefix(managed),
		}

		if !managed {
			data.Max = model.MaxPersonalKnowledgeBases
		}

		names := map[string]string{}

		for _, base := range bases {
			count, err := s.Knowledge.Store.CountKnowledgeDocuments(r.Context(), base.ID)
			if err != nil {
				s.pageError(w, r, err)

				return
			}

			name, found := names[base.StorageID]
			if !found {
				name = s.storageName(r, base.StorageID)
				names[base.StorageID] = name
			}

			data.Bases = append(data.Bases, view.KnowledgeBaseRow{
				Base: base, Documents: int(count), StorageName: name,
			})
		}

		data.Locations, err = s.knowledgeLocations(r, managed)
		if err != nil {
			s.pageError(w, r, err)

			return
		}

		switch {
		case !s.Knowledge.Available():
			data.Unavailable, _ = knowledgeMessage(service.ErrKnowledgeUnavailable)
		case !managed:
			if decision := s.Knowledge.PersonalAllowed(principal); !decision.Allowed {
				data.Refused = "Bases personnelles non autorisées. " + service.DecisionMessage(decision.Reason)
			}
		}

		data.FlashKind, data.Flash = flash(r)

		render(w, r, http.StatusOK, view.KnowledgeList(data))
	}
}

func (s *Server) handleKnowledgeSave(managed bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)

			return
		}

		principal := PrincipalFrom(r.Context())

		input := service.KnowledgeBaseInput{
			ID:          r.PostFormValue("id"),
			Name:        r.PostFormValue("name"),
			Description: r.PostFormValue("description"),
			StorageID:   r.PostFormValue("storage"),
		}

		var (
			base *model.KnowledgeBase
			err  error
		)

		if managed {
			base, err = s.Knowledge.SaveAdminBase(r.Context(), principal, input)
		} else {
			base, err = s.Knowledge.SavePersonalBase(r.Context(), principal, input)
		}

		target := knowledgePrefix(managed)
		if input.ID != "" {
			target += "/" + input.ID
		}

		if err != nil {
			s.failKnowledge(w, r, target, err)

			return
		}

		s.audit(r, "knowledge.base.save", base.ID, "ok")
		flashRedirect(w, r, knowledgePrefix(managed)+"/"+base.ID, "ok", "Base « "+base.Name+" » enregistrée.")
	}
}

func (s *Server) handleKnowledgeBase(managed bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal := PrincipalFrom(r.Context())

		base, err := s.knowledgeBase(r, managed)
		if err != nil {
			s.pageError(w, r, err)

			return
		}

		documents, err := s.Knowledge.Documents(r.Context(), base)
		if err != nil {
			s.pageError(w, r, err)

			return
		}

		sources, err := s.Knowledge.Store.ListKnowledgeSources(r.Context(), base.ID)
		if err != nil {
			s.pageError(w, r, err)

			return
		}

		kinds := map[string]model.KnowledgeSourceKind{}
		counts := map[string]int{}
		for _, source := range sources {
			kinds[source.ID] = source.Kind
		}
		for _, document := range documents {
			counts[document.SourceID]++
		}

		data := view.KnowledgeBaseData{
			Page:        s.Page(r, base.Name, knowledgeActive(managed)),
			Managed:     managed,
			Prefix:      knowledgePrefix(managed),
			Base:        *base,
			StorageName: s.storageName(r, base.StorageID),
			Extensions:  strings.Join(s.Knowledge.Extensions(), ", "),
		}

		names := map[string]string{}

		for _, source := range sources {
			if source.Kind != model.KnowledgeSourceWorkspace {
				continue
			}

			row := view.KnowledgeSourceRow{
				Source: source, Workspace: "Workspace supprimé", Documents: counts[source.ID],
			}
			if workspace, err := s.WorkspaceStore.GetWorkspace(r.Context(), source.WorkspaceID); err == nil && workspace.Status != model.WorkspaceDeleted {
				row.Workspace = workspace.Name
			}

			names[source.ID] = row.Workspace
			data.Sources = append(data.Sources, row)
		}

		for _, document := range documents {
			row := view.KnowledgeDocumentRow{Document: document, Origin: "Workspace « " + names[document.SourceID] + " »"}
			if kinds[document.SourceID] == model.KnowledgeSourceUpload {
				row.Origin, row.Deletable = "Fichier déposé", true
			}

			data.Documents = append(data.Documents, row)
		}

		if s.Workspaces != nil {
			workspaces, err := s.Workspaces.List(r.Context(), principal)
			if err != nil {
				s.pageError(w, r, err)

				return
			}

			for _, workspace := range workspaces {
				if workspace.OwnerID == principal.User.ID {
					data.Workspaces = append(data.Workspaces, workspace)
				}
			}
		}

		switch {
		case !s.Knowledge.Available():
			data.Unavailable, _ = knowledgeMessage(service.ErrKnowledgeUnavailable)
		case !managed && !s.Knowledge.PersonalAllowed(principal).Allowed:
			data.Refused = "Bases personnelles non autorisées. " + service.DecisionMessage(s.Knowledge.PersonalAllowed(principal).Reason)
		case base.StorageID != "":
			data.UploadURL = "/api/knowledge/bases/" + base.ID + "/files"
		}

		data.FlashKind, data.Flash = flash(r)

		render(w, r, http.StatusOK, view.KnowledgeBase(data))
	}
}

func (s *Server) handleKnowledgeDelete(managed bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		base, err := s.knowledgeBase(r, managed)
		if err != nil {
			s.pageError(w, r, err)

			return
		}

		if err := s.Knowledge.DeleteBase(r.Context(), base); err != nil {
			s.failKnowledge(w, r, knowledgePrefix(managed)+"/"+base.ID, err)

			return
		}

		s.audit(r, "knowledge.base.delete", base.ID, "ok")
		flashRedirect(w, r, knowledgePrefix(managed), "ok", "Base « "+base.Name+" » supprimée.")
	}
}

func (s *Server) handleKnowledgeDocumentDelete(managed bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		base, err := s.knowledgeBase(r, managed)
		if err != nil {
			s.pageError(w, r, err)

			return
		}

		target := knowledgePrefix(managed) + "/" + base.ID

		if err := s.Knowledge.DeleteDocument(r.Context(), base, r.PostFormValue("document")); err != nil {
			s.failKnowledge(w, r, target, err)

			return
		}

		s.audit(r, "knowledge.document.delete", base.ID, "ok")
		flashRedirect(w, r, target, "ok", "Document retiré de la base.")
	}
}

func (s *Server) handleKnowledgeSourceAdd(managed bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		base, err := s.knowledgeBase(r, managed)
		if err != nil {
			s.pageError(w, r, err)

			return
		}

		target := knowledgePrefix(managed) + "/" + base.ID

		source, err := s.Knowledge.AddWorkspaceSource(r.Context(), PrincipalFrom(r.Context()), base,
			r.PostFormValue("workspace"), r.PostFormValue("prefix"), r.PostFormValue("suffixes"))
		if err != nil {
			s.failKnowledge(w, r, target, err)

			return
		}

		s.audit(r, "knowledge.source.save", base.ID+"/"+source.WorkspaceID, "ok")
		flashRedirect(w, r, target, "ok", "La base suit le workspace. Son indexation commence.")
	}
}

func (s *Server) handleKnowledgeSourceSync(managed bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		base, err := s.knowledgeBase(r, managed)
		if err != nil {
			s.pageError(w, r, err)

			return
		}

		target := knowledgePrefix(managed) + "/" + base.ID

		if err := s.Knowledge.SyncNow(r.Context(), base, r.PostFormValue("source")); err != nil {
			s.failKnowledge(w, r, target, err)

			return
		}

		flashRedirect(w, r, target, "ok", "Synchronisation lancée.")
	}
}

func (s *Server) handleKnowledgeSourceDelete(managed bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		base, err := s.knowledgeBase(r, managed)
		if err != nil {
			s.pageError(w, r, err)

			return
		}

		target := knowledgePrefix(managed) + "/" + base.ID

		if err := s.Knowledge.RemoveSource(r.Context(), base, r.PostFormValue("source")); err != nil {
			s.failKnowledge(w, r, target, err)

			return
		}

		s.audit(r, "knowledge.source.delete", base.ID, "ok")
		flashRedirect(w, r, target, "ok", "La base ne suit plus ce workspace. Ses documents en sont retirés.")
	}
}

// maxKnowledgeBody bounds the body of a deposit: the largest file, with
// room to spare. The service refuses what goes over the file limit.
const maxKnowledgeBody = model.MaxKnowledgeFileBytes + 1<<20

// handleKnowledgeUpload receives one file in the body of the request, its
// name in the query. Pages cannot carry such a body: their forms are capped.
func (s *Server) handleKnowledgeUpload(w http.ResponseWriter, r *http.Request) {
	principal := PrincipalFrom(r.Context())

	base, err := s.Knowledge.Store.GetKnowledgeBase(r.Context(), r.PathValue("id"))
	if err != nil && !errors.Is(err, port.ErrNotFound) {
		s.WriteError(w, r, err)

		return
	}

	switch {
	case err != nil:
	case base.Personal():
		base, err = s.Knowledge.PersonalBase(r.Context(), principal, base.ID)
		if err == nil {
			err = principal.Require(model.ResourceKnowledge, model.PersonalKnowledge)
		}
	default:
		base, err = s.Knowledge.AdminBase(r.Context(), principal, base.ID)
	}

	if errors.Is(err, port.ErrNotFound) {
		writeAPIError(w, http.StatusNotFound, apiError{Code: "not_found", Message: "Base introuvable."})

		return
	}

	if err == nil {
		r.Body = http.MaxBytesReader(w, r.Body, maxKnowledgeBody)

		var document *model.KnowledgeDocument

		document, err = s.Knowledge.Upload(r.Context(), base, r.URL.Query().Get("name"), r.Body)
		if err == nil {
			s.audit(r, "knowledge.document.upload", base.ID, "ok")
			WriteJSON(w, http.StatusOK, map[string]any{"id": document.ID, "path": document.Path})

			return
		}
	}

	var (
		forbidden *service.ForbiddenError
		maxBytes  *http.MaxBytesError
	)

	message, known := knowledgeMessage(err)

	switch {
	case errors.As(err, &maxBytes):
		writeAPIError(w, http.StatusRequestEntityTooLarge, apiError{Code: "too_large", Message: "Le fichier dépasse 50 Mio."})
	case errors.As(err, &forbidden):
		writeAPIError(w, http.StatusForbidden, apiError{Code: "forbidden", Message: message, Reason: string(forbidden.Decision.Reason), Rule: forbidden.Decision.Rule})
	case errors.Is(err, service.ErrKnowledgeUnavailable):
		writeAPIError(w, http.StatusServiceUnavailable, apiError{Code: "knowledge_unavailable", Message: message})
	case known:
		writeAPIError(w, http.StatusUnprocessableEntity, apiError{Code: "invalid", Message: message})
	default:
		s.WriteError(w, r, err)
	}
}
