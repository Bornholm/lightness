package http

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/internal/http/view"
	"github.com/pkg/errors"
)

func (s *Server) mountWorkspacePages() {
	s.mux.Handle("GET /{$}", s.Authenticated(s.handleHome))
	s.mux.Handle("POST /workspaces", s.Authenticated(s.handleHomeCreate))
	s.mux.Handle("GET /w/{id}", s.Authenticated(s.handleWorkspaceApp))
	s.mux.Handle("GET /w/{id}/settings", s.Authenticated(s.handleWorkspacePage))
	s.mux.Handle("POST /w/{id}/rename", s.Authenticated(s.handleWorkspaceRenameForm))
	s.mux.Handle("POST /w/{id}/delete", s.Authenticated(s.handleWorkspaceDeleteForm))

	s.mux.Handle("GET /admin/storages", s.Admin(s.handleStorages))
	s.mux.Handle("POST /admin/storages", s.Admin(s.handleStorageSave))
	s.mux.Handle("POST /admin/storages/delete", s.Admin(s.handleStorageDelete))
	s.mux.Handle("POST /admin/storages/diagnose", s.Admin(s.handleStorageDiagnose))
	s.mux.Handle("POST /admin/storages/cleanup", s.Admin(s.handleStorageCleanup))

	s.mux.Handle("GET /admin/templates", s.Admin(s.handleTemplates))
	s.mux.Handle("POST /admin/templates", s.Admin(s.handleTemplatePublish))
	s.mux.Handle("POST /admin/templates/delete", s.Admin(s.handleTemplateDelete))

	s.mux.Handle("GET /admin/skills", s.Admin(s.handleSkills))
	s.mux.Handle("POST /admin/skills", s.Admin(s.handleSkillPublish))
	s.mux.Handle("POST /admin/skills/delete", s.Admin(s.handleSkillDelete))
}

// userMessage turns a service error into a sentence for a page. The second
// value is false for errors a user cannot act on.
func userMessage(err error) (string, bool) {
	var (
		dependency  *service.DependencyError
		unavailable *service.UnavailableError
		forbidden   *service.ForbiddenError
		notAllowed  *service.ModelNotAllowedError
		commit      *service.CommitError
		cleanup     *service.CleanupPendingError
	)

	switch {
	case errors.As(err, &dependency):
		return "Ce modèle a besoin de « " + dependency.ID + " » (" + string(dependency.Kind) + "), qui n'est pas disponible pour vous. Rien n'a été créé.", true
	case errors.As(err, &unavailable):
		return "L'emplacement de stockage n'est pas disponible.", true
	case errors.As(err, &forbidden):
		return forbidden.Message(), true
	case errors.As(err, &notAllowed):
		return "Ce modèle LLM ne vous est pas autorisé.", true
	case errors.As(err, &commit):
		return commitMessage(commit), true
	case errors.As(err, &cleanup):
		return "Le workspace est supprimé, mais le nettoyage du stockage a échoué. Un administrateur doit le relancer.", true
	case errors.Is(err, port.ErrInvalid):
		return "Saisie refusée : " + errors.Cause(err).Error() + ".", true
	default:
		return "", false
	}
}

func (s *Server) handleHome(w http.ResponseWriter, r *http.Request) {
	principal := PrincipalFrom(r.Context())

	workspaces, err := s.Workspaces.List(r.Context(), principal)
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	storages, err := s.allowedStorages(r)
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	personal, err := s.usablePersonalStorages(r)
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	templates, err := s.allowedTemplates(r)
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	models, err := s.LLM.Catalog(r.Context(), principal, nil)
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	data := view.HomeData{
		Page: s.Page(r, "Mes workspaces", ""), Workspaces: workspaces, Storages: storages, MyStorages: personal,
		PersonalAllowed: s.personalAllowed(r), Templates: templates, Models: models,
	}
	data.FlashKind, data.Flash = flash(r)

	render(w, r, http.StatusOK, view.Home(data))
}

func (s *Server) handleHomeCreate(w http.ResponseWriter, r *http.Request) {
	created, err := s.Workspaces.Create(r.Context(), PrincipalFrom(r.Context()), service.CreateRequest{
		Name:        r.PostFormValue("name"),
		StorageID:   r.PostFormValue("storage_id"),
		TemplateKey: r.PostFormValue("template_key"),
		ModelID:     r.PostFormValue("model_id"),
	})
	if err != nil {
		message, ok := userMessage(err)
		if !ok {
			s.pageError(w, r, err)

			return
		}

		flashRedirect(w, r, "/", "danger", message)

		return
	}

	target := "/w/" + created.Workspace.ID

	if len(created.Omitted) > 0 {
		names := make([]string, 0, len(created.Omitted))
		for _, dependency := range created.Omitted {
			names = append(names, dependency.ID)
		}

		flashRedirect(w, r, target, "warn", "Workspace créé. Éléments facultatifs du modèle indisponibles et omis : "+strings.Join(names, ", ")+".")

		return
	}

	flashRedirect(w, r, target, "ok", "Workspace créé.")
}

// handleWorkspaceApp serves the workspace application: chat, files and
// terminal. The page only carries what the script needs to start; everything
// else comes from the API, which checks every call.
func (s *Server) handleWorkspaceApp(w http.ResponseWriter, r *http.Request) {
	workspace, err := s.Workspaces.Get(r.Context(), PrincipalFrom(r.Context()), r.PathValue("id"))
	if err != nil {
		if message, ok := userMessage(err); ok {
			flashRedirect(w, r, "/", "danger", message)

			return
		}

		s.pageError(w, r, err)

		return
	}

	if !appBuilt() {
		target := "/w/" + workspace.ID + "/settings"
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}

		http.Redirect(w, r, target, http.StatusSeeOther)

		return
	}

	render(w, r, http.StatusOK, view.WorkspaceApp(s.Page(r, workspace.Name, ""), workspace.ID))
}

func (s *Server) handleWorkspacePage(w http.ResponseWriter, r *http.Request) {
	workspace, err := s.Workspaces.Get(r.Context(), PrincipalFrom(r.Context()), r.PathValue("id"))
	if err != nil {
		if message, ok := userMessage(err); ok {
			flashRedirect(w, r, "/", "danger", message)

			return
		}

		s.pageError(w, r, err)

		return
	}

	manifest, err := s.Workspaces.Manifest(r.Context(), workspace)
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	data := view.WorkspaceData{Page: s.Page(r, workspace.Name, ""), Workspace: *workspace, StorageName: workspace.StorageID}

	if location, err := s.WorkspaceStore.GetStorage(r.Context(), workspace.StorageID); err == nil {
		data.StorageName = location.Name
	}

	for _, p := range service.SortedPaths(manifest) {
		entry := manifest[p]
		data.Files = append(data.Files, view.FileRow{Path: p, SHA256: entry.SHA256, Size: entry.Size, Dir: entry.Dir})
	}

	data.FlashKind, data.Flash = flash(r)

	render(w, r, http.StatusOK, view.Workspace(data))
}

func (s *Server) handleWorkspaceRenameForm(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	if _, err := s.Workspaces.Rename(r.Context(), PrincipalFrom(r.Context()), id, r.PostFormValue("name")); err != nil {
		message, ok := userMessage(err)
		if !ok {
			s.pageError(w, r, err)

			return
		}

		flashRedirect(w, r, "/w/"+id+"/settings", "danger", message)

		return
	}

	flashRedirect(w, r, "/w/"+id+"/settings", "ok", "Workspace renommé.")
}

func (s *Server) handleWorkspaceDeleteForm(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	err := s.Workspaces.Delete(r.Context(), PrincipalFrom(r.Context()), id, r.PostFormValue("confirm_name"))

	var cleanup *service.CleanupPendingError

	switch {
	case err == nil:
		flashRedirect(w, r, "/", "ok", "Workspace supprimé.")
	case errors.As(err, &cleanup):
		message, _ := userMessage(err)
		flashRedirect(w, r, "/", "warn", message)
	case errors.Is(err, port.ErrInvalid):
		flashRedirect(w, r, "/w/"+id+"/settings", "danger", "Le nom saisi ne correspond pas. Rien n'a été supprimé.")
	default:
		s.pageError(w, r, err)
	}
}

func (s *Server) storageKinds() []view.StorageKind {
	kinds := make([]view.StorageKind, 0)

	for _, kind := range s.Storages.Kinds() {
		fields := make([]view.StorageField, 0, len(kind.Fields))
		for _, f := range kind.Fields {
			fields = append(fields, view.StorageField{Key: f.Key, Label: f.Label, Secret: f.Secret, Required: f.Required})
		}

		kinds = append(kinds, view.StorageKind{Name: kind.Name, Fields: fields})
	}

	return kinds
}

func (s *Server) handleStorages(w http.ResponseWriter, r *http.Request) {
	locations, err := s.WorkspaceStore.ListStorages(r.Context())
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	failed, err := s.WorkspaceStore.ListWorkspacesByStatus(r.Context(), model.WorkspaceCleanupFailed)
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	data := view.StoragesData{
		Page: s.Page(r, "Emplacements de stockage", "storages"), Locations: locations, Kinds: s.storageKinds(), Failed: failed,
	}
	data.FlashKind, data.Flash = flash(r)

	render(w, r, http.StatusOK, view.Storages(data))
}

func (s *Server) handleStorageSave(w http.ResponseWriter, r *http.Request) {
	const page = "/admin/storages"

	now := time.Now()
	location := &model.StorageLocation{CreatedAt: now}

	if id := r.PostFormValue("id"); id != "" {
		existing, err := s.administeredStorage(r, id)
		if err != nil {
			s.pageError(w, r, err)

			return
		}

		location = existing
	} else {
		// The kind of a location never changes: its objects would not
		// follow.
		location.Kind = r.PostFormValue("kind")
	}

	kind, ok := s.Storages.Kind(location.Kind)
	if !ok {
		flashRedirect(w, r, page, "danger", "Type de connecteur inconnu.")

		return
	}

	location.Name = strings.TrimSpace(r.PostFormValue("name"))
	location.QuotaBytes = max(formInt(r, "quota_bytes"), 0)
	location.Enabled = r.PostFormValue("enabled") == "true"
	location.UpdatedAt = now
	location.Config = map[string]string{}

	if location.Name == "" {
		flashRedirect(w, r, page, "danger", "L'emplacement n'a pas de nom.")

		return
	}

	for _, field := range kind.Fields {
		key := field.Key
		if field.Secret {
			key += "_ref"
		}

		value := strings.TrimSpace(r.PostFormValue("config_" + key))

		switch {
		case value == "" && field.Required:
			flashRedirect(w, r, page, "danger", "Champ obligatoire manquant : "+field.Label+".")

			return
		case value == "":
			continue
		case field.Secret && !strings.HasPrefix(value, "env:") && !strings.HasPrefix(value, "file:"):
			flashRedirect(w, r, page, "danger", field.Label+" : donnez une référence env:NOM ou file:/chemin, jamais le secret.")

			return
		}

		location.Config[key] = value
	}

	if err := s.WorkspaceStore.SaveStorage(r.Context(), location); err != nil {
		s.pageError(w, r, err)

		return
	}

	s.audit(r, "storage.save", location.ID, "ok")
	flashRedirect(w, r, page, "ok", "Emplacement enregistré. Lancez le diagnostic pour le vérifier.")
}

// administeredStorage returns a location the administration manages. A
// personal location is not one: the administration does not see it.
func (s *Server) administeredStorage(r *http.Request, id string) (*model.StorageLocation, error) {
	location, err := s.WorkspaceStore.GetStorage(r.Context(), id)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	if location.Personal() {
		return nil, errors.WithStack(port.ErrNotFound)
	}

	return location, nil
}

func (s *Server) handleStorageDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PostFormValue("id")

	if _, err := s.administeredStorage(r, id); err != nil {
		s.pageError(w, r, err)

		return
	}

	err := s.WorkspaceStore.DeleteStorage(r.Context(), id)
	if errors.Is(err, port.ErrConflict) {
		flashRedirect(w, r, "/admin/storages", "danger", "Des workspaces vivent encore sur cet emplacement. Désactivez-le plutôt.")

		return
	}
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	s.audit(r, "storage.delete", id, "ok")
	flashRedirect(w, r, "/admin/storages", "ok", "Emplacement retiré. Son contenu n'a pas été touché.")
}

func (s *Server) handleStorageDiagnose(w http.ResponseWriter, r *http.Request) {
	const page = "/admin/storages"

	location, err := s.administeredStorage(r, r.PostFormValue("id"))
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	connector, err := s.Storages.Open(r.Context(), location)
	if err == nil {
		err = service.Diagnose(r.Context(), connector)
	}

	if err != nil {
		s.audit(r, "storage.diagnose", location.ID, "failed")
		// The cause may quote a host or a path, which an administrator
		// needs. Connectors keep credentials out of their errors.
		flashRedirect(w, r, page, "danger", "Diagnostic de « "+location.Name+" » en échec : "+err.Error())

		return
	}

	s.audit(r, "storage.diagnose", location.ID, "ok")
	flashRedirect(w, r, page, "ok", "Diagnostic de « "+location.Name+" » réussi : écriture, publication, lecture et suppression.")
}

func (s *Server) handleStorageCleanup(w http.ResponseWriter, r *http.Request) {
	id := r.PostFormValue("id")

	if err := s.Workspaces.RetryCleanup(r.Context(), id); err != nil {
		if errors.Is(err, port.ErrNotFound) {
			s.pageError(w, r, err)

			return
		}

		s.audit(r, "workspace.cleanup", id, "failed")
		flashRedirect(w, r, "/admin/storages", "danger", "Le nettoyage a encore échoué.")

		return
	}

	s.audit(r, "workspace.cleanup", id, "ok")
	flashRedirect(w, r, "/admin/storages", "ok", "Nettoyage terminé.")
}

const templateExample = `{
  "description": "Analyse de fichiers CSV",
  "files": [
    {"path": "AGENTS.md", "content": "# Consignes\n"}
  ],
  "dependencies": [
    {"kind": "tool", "id": "shell_exec", "required": true}
  ],
  "default_model": "",
  "restrictions": {}
}`

var templateKey = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

func (s *Server) handleTemplates(w http.ResponseWriter, r *http.Request) {
	templates, err := s.WorkspaceStore.ListTemplates(r.Context())
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	data := view.TemplatesData{
		Page: s.Page(r, "Modèles de workspace", "templates"), Templates: templates, Specs: map[string]string{}, Example: templateExample,
	}

	for _, template := range templates {
		encoded, _ := json.MarshalIndent(template.Spec, "", "  ")
		data.Specs[template.Key] = string(encoded)
	}

	data.FlashKind, data.Flash = flash(r)

	render(w, r, http.StatusOK, view.Templates(data))
}

func (s *Server) handleTemplatePublish(w http.ResponseWriter, r *http.Request) {
	const page = "/admin/templates"

	now := time.Now()
	template := &model.WorkspaceTemplate{
		Key:         r.PostFormValue("key"),
		Name:        strings.TrimSpace(r.PostFormValue("name")),
		UpdatedAt:   now,
		PublishedAt: &now,
	}

	decoder := json.NewDecoder(strings.NewReader(r.PostFormValue("spec")))
	decoder.DisallowUnknownFields()

	var problem string

	switch err := decoder.Decode(&template.Spec); {
	case !templateKey.MatchString(template.Key):
		problem = "La clé doit être faite de minuscules, de chiffres et de tirets."
	case template.Name == "":
		problem = "Le modèle n'a pas de nom."
	case err != nil:
		problem = "Le contenu n'est pas un JSON valide : " + err.Error()
	}

	seen := map[string]bool{}

	for _, file := range template.Spec.Files {
		if problem != "" {
			break
		}

		if _, err := service.NormalizePath(file.Path); err != nil || seen[file.Path] {
			problem = "Chemin de fichier refusé ou en double : " + file.Path
		}

		seen[file.Path] = true
	}

	for _, dependency := range template.Spec.Dependencies {
		if problem == "" && (dependency.ID == "" || !model.ValidResourceKind(dependency.Kind)) {
			problem = "Dépendance invalide : " + string(dependency.Kind) + " " + dependency.ID
		}
	}

	for kind := range template.Spec.Restrictions {
		if problem == "" && !model.ValidResourceKind(kind) {
			problem = "Famille de restriction inconnue : " + string(kind)
		}
	}

	if problem != "" {
		flashRedirect(w, r, page, "danger", problem)

		return
	}

	if err := s.WorkspaceStore.PublishTemplate(r.Context(), template); err != nil {
		s.pageError(w, r, err)

		return
	}

	s.audit(r, "template.publish", template.Key, "ok")
	flashRedirect(w, r, page, "ok", "Modèle « "+template.Name+" » publié. Les workspaces existants ne changent pas.")
}

func (s *Server) handleTemplateDelete(w http.ResponseWriter, r *http.Request) {
	key := r.PostFormValue("key")

	if err := s.WorkspaceStore.DeleteTemplate(r.Context(), key); err != nil {
		s.pageError(w, r, err)

		return
	}

	s.audit(r, "template.delete", key, "ok")
	flashRedirect(w, r, "/admin/templates", "ok", "Modèle supprimé. Les workspaces créés à partir de lui restent intacts.")
}

// knownStorages and knownTemplates feed the policy form.
func (s *Server) knownStorages(r *http.Request) ([]view.KnownResource, error) {
	locations, err := s.WorkspaceStore.ListStorages(r.Context())
	if err != nil {
		return nil, errors.WithStack(err)
	}

	known := make([]view.KnownResource, 0, len(locations)+1)
	for _, location := range locations {
		known = append(known, view.KnownResource{ID: location.ID, Label: location.Name})
	}

	known = append(known, view.KnownResource{ID: model.PersonalStorages, Label: "Emplacements personnels"})

	return known, nil
}

func (s *Server) knownTemplates(r *http.Request) ([]view.KnownResource, error) {
	templates, err := s.WorkspaceStore.ListTemplates(r.Context())
	if err != nil {
		return nil, errors.WithStack(err)
	}

	known := make([]view.KnownResource, 0, len(templates))
	for _, template := range templates {
		known = append(known, view.KnownResource{ID: template.Key, Label: template.Name})
	}

	return known, nil
}

func (s *Server) handleSkills(w http.ResponseWriter, r *http.Request) {
	skills, err := s.Conversations.Store.ListSkills(r.Context())
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	data := view.SkillsData{Page: s.Page(r, "Skills administrés", "skills"), Skills: skills}
	data.FlashKind, data.Flash = flash(r)

	render(w, r, http.StatusOK, view.Skills(data))
}

func (s *Server) handleSkillPublish(w http.ResponseWriter, r *http.Request) {
	const page = "/admin/skills"

	skill := &model.Skill{
		Key:         r.PostFormValue("key"),
		Name:        strings.TrimSpace(r.PostFormValue("name")),
		Description: strings.TrimSpace(r.PostFormValue("description")),
		Content:     r.PostFormValue("content"),
		PublishedAt: time.Now(),
	}

	switch {
	case !templateKey.MatchString(skill.Key):
		flashRedirect(w, r, page, "danger", "La clé doit être faite de minuscules, de chiffres et de tirets.")

		return
	case skill.Name == "" || skill.Description == "" || strings.TrimSpace(skill.Content) == "":
		flashRedirect(w, r, page, "danger", "Un skill a un nom, une description et un contenu.")

		return
	case len(skill.Content) > 64<<10 || len(skill.Description) > 600:
		flashRedirect(w, r, page, "danger", "Le contenu dépasse 64 Kio, ou la description est trop longue.")

		return
	}

	if err := s.Conversations.Store.PublishSkill(r.Context(), skill); err != nil {
		s.pageError(w, r, err)

		return
	}

	s.audit(r, "skill.publish", skill.Key, "ok")
	flashRedirect(w, r, page, "ok", "Skill « "+skill.Name+" » publié.")
}

func (s *Server) handleSkillDelete(w http.ResponseWriter, r *http.Request) {
	key := r.PostFormValue("key")

	if err := s.Conversations.Store.DeleteSkill(r.Context(), key); err != nil {
		s.pageError(w, r, err)

		return
	}

	s.audit(r, "skill.delete", key, "ok")
	flashRedirect(w, r, "/admin/skills", "ok", "Skill supprimé.")
}
