package http

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/internal/http/view"
	"github.com/bornholm/lightness/sdk/plugin/settings"
	"github.com/pkg/errors"
)

// The pages of the objects exist twice: in the administration for the objects
// of the instance, and under /objects for the ones of a user.
func (s *Server) mountPluginObjects() {
	// Without the right, a user still sees and deletes what they own.
	allowed := func(next func(http.ResponseWriter, *http.Request, objectPage)) func(http.ResponseWriter, *http.Request, objectPage) {
		return func(w http.ResponseWriter, r *http.Request, page objectPage) {
			if page.Refused != "" {
				flashRedirect(w, r, page.URL, "danger", page.Refused)

				return
			}
			next(w, r, page)
		}
	}

	mount := func(page string, guard func(http.HandlerFunc) http.Handler, personal bool) {
		handle := func(pattern string, next func(http.ResponseWriter, *http.Request, objectPage)) {
			s.mux.Handle(pattern, guard(func(w http.ResponseWriter, r *http.Request) {
				page, err := s.objectPage(r, personal)
				if err != nil {
					s.pageError(w, r, err)

					return
				}
				next(w, r, page)
			}))
		}

		handle("GET "+page, s.handleObjects)
		handle("GET "+page+"/edit", allowed(s.handleObjectForm))
		handle("POST "+page+"/edit", allowed(s.handleObjectSave))
		handle("POST "+page+"/delete", s.handleObjectDelete)
		handle("POST "+page+"/confirm", s.handleObjectConfirm)
		handle("POST "+page+"/sync", allowed(s.handleObjectSync))
	}

	mount("/admin/objects/{plugin}/{type}", s.Admin, false)
	mount("/objects/{plugin}/{type}", s.Authenticated, true)
}

// objectPage is a type of object with the owner of the objects a page shows.
type objectPage struct {
	service.PluginObjectKind
	// Owner is empty for the instance.
	Owner string
	URL   string
	// Refused says why the user may not make objects of their own.
	Refused string
}

// active marks the page in the navigation.
func (p objectPage) active() string {
	if p.Owner != "" {
		return view.ActiveMyObjects + p.URL
	}

	return p.URL
}

func (p objectPage) audit(action string) string {
	if p.Owner != "" {
		return "plugin_object.personal." + action
	}

	return "plugin_object." + action
}

// objectPage returns the type a page is about, or ErrNotFound for one that has
// no object there.
func (s *Server) objectPage(r *http.Request, personal bool) (objectPage, error) {
	kind, err := s.PluginObjects.Kind(r.PathValue("plugin"), r.PathValue("type"))
	if err != nil {
		return objectPage{}, err
	}

	if !personal {
		if !kind.HasScope(settings.ScopeInstance) {
			return objectPage{}, errors.WithStack(port.ErrNotFound)
		}

		return objectPage{PluginObjectKind: kind, URL: objectsURL(kind, false)}, nil
	}

	principal := PrincipalFrom(r.Context())
	page := objectPage{PluginObjectKind: kind, Owner: principal.User.ID, URL: objectsURL(kind, true)}

	var forbidden *service.ForbiddenError
	switch err := kind.RequirePersonal(principal); {
	case errors.As(err, &forbidden):
		page.Refused = "Votre rôle ne permet pas d'en créer. " + forbidden.Message()
	case err != nil:
		return objectPage{}, err
	}

	return page, nil
}

func objectsURL(kind service.PluginObjectKind, personal bool) string {
	path := "/objects/" + url.PathEscape(kind.PluginID) + "/" + url.PathEscape(kind.ID)
	if personal {
		return path
	}

	return "/admin" + path
}

// objectPages lists the pages of the types an administrator creates.
func (s *Server) objectPages() []view.SearchItem {
	var pages []view.SearchItem
	for _, kind := range s.PluginObjects.Kinds() {
		if kind.HasScope(settings.ScopeInstance) {
			pages = append(pages, view.SearchItem{Label: kind.Plural, Kind: "Page", URL: objectsURL(kind, false)})
		}
	}

	return pages
}

// myObjectPages lists the pages of the types the user makes, or made before
// they lost the right.
func (s *Server) myObjectPages(ctx context.Context, principal *service.Principal) []view.SearchItem {
	var pages []view.SearchItem
	for _, kind := range s.PluginObjects.PersonalKinds() {
		if kind.RequirePersonal(principal) != nil {
			owned, err := s.PluginObjects.Store.OwnsPluginObjects(ctx, kind.PluginID, kind.ID, principal.User.ID)
			if err != nil {
				slog.ErrorContext(ctx, "could not look for the objects of a user", slog.Any("error", err))
			}
			if !owned {
				continue
			}
		}
		pages = append(pages, view.SearchItem{Label: kind.Plural, Kind: "Page", URL: objectsURL(kind, true)})
	}

	return pages
}

// objectPolicyKinds returns a family of the policies for each type of object.
func (s *Server) objectPolicyKinds() []PolicyKindSpec {
	var specs []PolicyKindSpec

	for _, kind := range s.PluginObjects.Kinds() {
		hint := "Objets du plugin " + kind.PluginID + ", en lecture seule. " + kind.ShareWarning
		if kind.HasScope(settings.ScopePersonal) {
			hint += " « Tout » ne couvre pas les objets personnels."
		}

		key := model.ObjectKey(kind.PluginID, kind.ID)
		specs = append(specs, PolicyKindSpec{
			// Neither identifier holds a dot.
			Key: "object." + kind.PluginID + "." + kind.ID, Object: key, Kind: model.ObjectKind(kind.PluginID, kind.ID),
			Label: kind.Plural, Hint: strings.TrimSpace(hint),
			Get: func(d *model.PolicyDocument) *model.ListRule {
				if d.Objects == nil {
					d.Objects = map[string]*model.ListRule{}
				}
				if d.Objects[key] == nil {
					d.Objects[key] = &model.ListRule{}
				}

				return d.Objects[key]
			},
			Known: func(r *http.Request) ([]view.KnownResource, error) {
				objects, err := s.PluginObjects.List(r.Context(), kind, "")
				if err != nil {
					return nil, errors.WithStack(err)
				}

				known := make([]view.KnownResource, 0, len(objects))
				for _, object := range objects {
					known = append(known, view.KnownResource{ID: object.ID, Label: object.Name})
				}
				if kind.HasScope(settings.ScopePersonal) {
					known = append(known, view.KnownResource{ID: model.PersonalObjects, Label: "Créer les siens"})
				}

				return known, nil
			},
		})
	}

	return specs
}

// keepObjectRules drops the empty rules of a form, and keeps the previous ones
// of the types it did not show.
func keepObjectRules(rules, previous map[string]*model.ListRule, shown map[string]bool) map[string]*model.ListRule {
	kept := map[string]*model.ListRule{}
	for key, rule := range previous {
		if !shown[key] {
			kept[key] = rule
		}
	}
	for key, rule := range rules {
		if shown[key] {
			kept[key] = rule
		}
	}

	for key, rule := range kept {
		if rule == nil || len(rule.Allow)+len(rule.Deny) == 0 {
			delete(kept, key)
		}
	}
	if len(kept) == 0 {
		return nil
	}

	return kept
}

func (s *Server) handleObjects(w http.ResponseWriter, r *http.Request, kind objectPage) {
	objects, err := s.PluginObjects.List(r.Context(), kind.PluginObjectKind, kind.Owner)
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	data := view.ObjectsData{
		Page: s.Page(r, kind.Plural, kind.active()), Kind: kind.PluginObjectKind, Personal: kind.Owner != "", Refused: kind.Refused, URL: kind.URL, Objects: objects,
		Running: s.PluginJobs.Running(kind.PluginID),
	}
	data.FlashKind, data.Flash = flash(r)

	job, err := s.PluginObjects.Store.GetPluginJob(r.Context(), kind.PluginID)
	if err != nil && !errors.Is(err, port.ErrNotFound) {
		s.pageError(w, r, err)

		return
	}
	data.Job = job

	render(w, r, http.StatusOK, view.Objects(data))
}

func (s *Server) objectForm(w http.ResponseWriter, r *http.Request, kind objectPage, status int, input service.PluginObjectInput, fault *service.PluginObjectError, fill func(*view.ObjectFormData)) {
	locations, err := s.ReadLocations.ListReadLocations(r.Context(), kind.Owner)
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	data := view.ObjectFormData{
		Page: s.Page(r, kind.Label, kind.active()), Kind: kind.PluginObjectKind, Personal: kind.Owner != "", URL: kind.URL, Locations: locations,
		ID: input.ID, Name: input.Name, Enabled: input.Enabled, Inputs: view.ObjectInputs(kind.Fields, input.Values, fault),
	}
	if fault != nil {
		data.Fault = "Rien n'a été enregistré. Corrigez le champ signalé."
		if fault.Path == "" {
			data.Fault = view.ObjectFault(fault, settings.ObjectField{})
		}
	}
	if fill != nil {
		fill(&data)
	}

	render(w, r, status, view.ObjectForm(data))
}

func (s *Server) handleObjectForm(w http.ResponseWriter, r *http.Request, kind objectPage) {
	input := service.PluginObjectInput{Enabled: true}
	if id := r.URL.Query().Get("id"); id != "" {
		object, err := s.PluginObjects.Get(r.Context(), kind.PluginObjectKind, kind.Owner, id)
		if err != nil {
			s.pageError(w, r, err)

			return
		}
		input = service.PluginObjectInput{ID: object.ID, Name: object.Name, Enabled: object.Enabled, Values: json.RawMessage(object.Values)}
	}

	s.objectForm(w, r, kind, http.StatusOK, input, nil, nil)
}

// maxFormItems bounds the items a form may hold, whatever it says.
const maxFormItems = 100

// objectValues reads the values of an object from its form. A value that is
// not of its type is kept as it was typed: the check of the object refuses it,
// and the form shows it again. action adds or removes the item of a group.
func objectValues(r *http.Request, fields []settings.ObjectField, prefix, action string) map[string]any {
	values := make(map[string]any, len(fields))

	for _, field := range fields {
		path := prefix + field.Name
		text := r.PostFormValue("f_" + path)

		switch field.Type {
		case settings.FieldGroup:
			count, _ := strconv.Atoi(r.PostFormValue("n_" + path))
			items := []any{}
			for i := range min(max(count, 0), maxFormItems) {
				item := path + "." + strconv.Itoa(i)
				if action != "remove:"+item {
					items = append(items, objectValues(r, field.Fields, item+".", action))
				}
			}
			if action == "add:"+path && len(items) < maxFormItems {
				items = append(items, map[string]any{})
			}
			values[field.Name] = items

		case settings.FieldBoolean:
			values[field.Name] = text == "true"

		case settings.FieldInteger:
			text = strings.TrimSpace(text)
			if n, err := strconv.ParseInt(text, 10, 64); err == nil {
				values[field.Name] = n
			} else if text != "" {
				// Left empty, the number takes its default.
				values[field.Name] = text
			}

		case settings.FieldStrings, settings.FieldPatterns:
			lines := []string{}
			for line := range strings.Lines(text) {
				if line = strings.TrimSpace(line); line != "" {
					lines = append(lines, line)
				}
			}
			values[field.Name] = lines

		default:
			values[field.Name] = strings.TrimSpace(text)
		}
	}

	return values
}

func (s *Server) handleObjectSave(w http.ResponseWriter, r *http.Request, kind objectPage) {
	action := r.PostFormValue("action")

	values, err := json.Marshal(objectValues(r, kind.Fields, "", action))
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	input := service.PluginObjectInput{
		ID: r.PostFormValue("id"), Name: r.PostFormValue("name"), Enabled: r.PostFormValue("enabled") == "true", Values: values,
	}

	if strings.HasPrefix(action, "add:") || strings.HasPrefix(action, "remove:") {
		s.objectForm(w, r, kind, http.StatusOK, input, nil, nil)

		return
	}

	if action == "preview" {
		s.previewObject(w, r, kind, input)

		return
	}

	object, err := s.PluginObjects.Save(r.Context(), kind.PluginObjectKind, kind.Owner, input)

	var fault *service.PluginObjectError
	if errors.As(err, &fault) {
		s.objectForm(w, r, kind, http.StatusUnprocessableEntity, input, fault, nil)

		return
	}
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	s.audit(r, kind.audit("save"), object.ID, "ok")
	flashRedirect(w, r, kind.URL, "ok", "« "+object.Name+" » est enregistré.")
}

func (s *Server) previewObject(w http.ResponseWriter, r *http.Request, kind objectPage, input service.PluginObjectInput) {
	table, err := s.PluginJobs.Preview(r.Context(), kind.PluginObjectKind, kind.Owner, input)

	var fault *service.PluginObjectError
	if errors.As(err, &fault) {
		s.objectForm(w, r, kind, http.StatusUnprocessableEntity, input, fault, nil)

		return
	}

	s.objectForm(w, r, kind, http.StatusOK, input, nil, func(data *view.ObjectFormData) {
		if err == nil {
			data.Preview = table
			return
		}

		slog.WarnContext(r.Context(), "plugin preview failed", slog.String("plugin", kind.PluginID), slog.Any("error", err))
		data.PreviewFault = "L'aperçu a échoué. L'emplacement ne répond pas, ou les dossiers que visent vos règles sont trop nombreux pour être lus en une minute. Lancez son diagnostic, ou précisez les fichiers à inclure, par exemple Projets/**."
	})
}

func (s *Server) handleObjectDelete(w http.ResponseWriter, r *http.Request, kind objectPage) {
	id := r.PostFormValue("id")
	if err := s.PluginObjects.Delete(r.Context(), kind.PluginObjectKind, kind.Owner, id); err != nil {
		s.pageError(w, r, err)

		return
	}

	s.audit(r, kind.audit("delete"), id, "ok")
	flashRedirect(w, r, kind.URL, "ok", "Suppression faite. Les fichiers des emplacements n'ont pas été touchés.")
}

func (s *Server) handleObjectConfirm(w http.ResponseWriter, r *http.Request, kind objectPage) {
	id := r.PostFormValue("id")
	err := s.PluginObjects.Confirm(r.Context(), kind.PluginObjectKind, kind.Owner, id, r.PostFormValue("key"))
	if errors.Is(err, port.ErrConflict) {
		flashRedirect(w, r, kind.URL, "warn", "La demande a changé entre-temps. Relisez-la avant de confirmer.")

		return
	}
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	s.audit(r, kind.audit("confirm"), id, "ok")
	flashRedirect(w, r, kind.URL, "ok", "C'est confirmé. La tâche du plugin va en tenir compte.")
}

func (s *Server) handleObjectSync(w http.ResponseWriter, r *http.Request, kind objectPage) {
	if kind.Job == nil {
		s.pageError(w, r, errors.WithStack(port.ErrNotFound))

		return
	}

	s.PluginJobs.Ask(kind.PluginID)
	s.audit(r, kind.audit("sync"), kind.PluginID, "ok")
	flashRedirect(w, r, kind.URL, "ok", "La synchronisation va commencer.")
}
