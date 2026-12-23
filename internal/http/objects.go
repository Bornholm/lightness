package http

import (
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

func (s *Server) mountPluginObjects() {
	const page = "/admin/objects/{plugin}/{type}"

	s.mux.Handle("GET "+page, s.Admin(s.handleObjects))
	s.mux.Handle("GET "+page+"/edit", s.Admin(s.handleObjectForm))
	s.mux.Handle("POST "+page+"/edit", s.Admin(s.handleObjectSave))
	s.mux.Handle("POST "+page+"/delete", s.Admin(s.handleObjectDelete))
	s.mux.Handle("POST "+page+"/confirm", s.Admin(s.handleObjectConfirm))
	s.mux.Handle("POST "+page+"/sync", s.Admin(s.handleObjectSync))
}

func objectsURL(kind service.PluginObjectKind) string {
	return "/admin/objects/" + url.PathEscape(kind.PluginID) + "/" + url.PathEscape(kind.ID)
}

// objectPages lists the pages of the types an administrator creates.
func (s *Server) objectPages() []view.SearchItem {
	var pages []view.SearchItem
	for _, kind := range s.PluginObjects.Kinds() {
		if kind.HasScope(settings.ScopeInstance) {
			pages = append(pages, view.SearchItem{Label: kind.Plural, Kind: "Page", URL: objectsURL(kind)})
		}
	}

	return pages
}

// objectPolicyKinds returns a family of the policies for each type of object
// of the instance.
func (s *Server) objectPolicyKinds() []PolicyKindSpec {
	var specs []PolicyKindSpec

	for _, kind := range s.PluginObjects.Kinds() {
		if !kind.HasScope(settings.ScopeInstance) {
			continue
		}

		key := model.ObjectKey(kind.PluginID, kind.ID)
		specs = append(specs, PolicyKindSpec{
			// Neither identifier holds a dot.
			Key: "object." + kind.PluginID + "." + kind.ID, Object: key, Kind: model.ObjectKind(kind.PluginID, kind.ID),
			Label: kind.Plural, Hint: strings.TrimSpace("Objets du plugin " + kind.PluginID + ", en lecture seule. " + kind.ShareWarning),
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
				objects, err := s.PluginObjects.ListInstance(r.Context(), kind)
				if err != nil {
					return nil, errors.WithStack(err)
				}

				known := make([]view.KnownResource, 0, len(objects))
				for _, object := range objects {
					known = append(known, view.KnownResource{ID: object.ID, Label: object.Name})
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

// objectKind returns the type a page is about, or answers 404.
func (s *Server) objectKind(w http.ResponseWriter, r *http.Request) (service.PluginObjectKind, bool) {
	kind, err := s.PluginObjects.Kind(r.PathValue("plugin"), r.PathValue("type"))
	if err == nil && !kind.HasScope(settings.ScopeInstance) {
		err = errors.WithStack(port.ErrNotFound)
	}
	if err != nil {
		s.pageError(w, r, err)

		return kind, false
	}

	return kind, true
}

func (s *Server) handleObjects(w http.ResponseWriter, r *http.Request) {
	kind, ok := s.objectKind(w, r)
	if !ok {
		return
	}

	objects, err := s.PluginObjects.ListInstance(r.Context(), kind)
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	data := view.ObjectsData{
		Page: s.Page(r, kind.Plural, objectsURL(kind)), Kind: kind, URL: objectsURL(kind), Objects: objects,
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

func (s *Server) objectForm(w http.ResponseWriter, r *http.Request, kind service.PluginObjectKind, status int, input service.PluginObjectInput, fault *service.PluginObjectError, fill func(*view.ObjectFormData)) {
	locations, err := s.ReadLocations.ListReadLocations(r.Context())
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	data := view.ObjectFormData{
		Page: s.Page(r, kind.Label, objectsURL(kind)), Kind: kind, URL: objectsURL(kind), Locations: locations,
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

func (s *Server) handleObjectForm(w http.ResponseWriter, r *http.Request) {
	kind, ok := s.objectKind(w, r)
	if !ok {
		return
	}

	input := service.PluginObjectInput{Enabled: true}
	if id := r.URL.Query().Get("id"); id != "" {
		object, err := s.PluginObjects.GetInstance(r.Context(), kind, id)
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

func (s *Server) handleObjectSave(w http.ResponseWriter, r *http.Request) {
	kind, ok := s.objectKind(w, r)
	if !ok {
		return
	}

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

	object, err := s.PluginObjects.SaveInstance(r.Context(), kind, input)

	var fault *service.PluginObjectError
	if errors.As(err, &fault) {
		s.objectForm(w, r, kind, http.StatusUnprocessableEntity, input, fault, nil)

		return
	}
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	s.audit(r, "plugin_object.save", object.ID, "ok")
	flashRedirect(w, r, objectsURL(kind), "ok", "« "+object.Name+" » est enregistré.")
}

func (s *Server) previewObject(w http.ResponseWriter, r *http.Request, kind service.PluginObjectKind, input service.PluginObjectInput) {
	table, err := s.PluginJobs.PreviewInstance(r.Context(), kind, input)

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
		data.PreviewFault = "L'aperçu a échoué. L'emplacement ne répond peut-être pas : lancez son diagnostic, puis réessayez."
	})
}

func (s *Server) handleObjectDelete(w http.ResponseWriter, r *http.Request) {
	kind, ok := s.objectKind(w, r)
	if !ok {
		return
	}

	id := r.PostFormValue("id")
	if err := s.PluginObjects.DeleteInstance(r.Context(), kind, id); err != nil {
		s.pageError(w, r, err)

		return
	}

	s.audit(r, "plugin_object.delete", id, "ok")
	flashRedirect(w, r, objectsURL(kind), "ok", "Suppression faite. Les fichiers des emplacements n'ont pas été touchés.")
}

func (s *Server) handleObjectConfirm(w http.ResponseWriter, r *http.Request) {
	kind, ok := s.objectKind(w, r)
	if !ok {
		return
	}

	id := r.PostFormValue("id")
	err := s.PluginObjects.ConfirmInstance(r.Context(), kind, id, r.PostFormValue("key"))
	if errors.Is(err, port.ErrConflict) {
		flashRedirect(w, r, objectsURL(kind), "warn", "La demande a changé entre-temps. Relisez-la avant de confirmer.")

		return
	}
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	s.audit(r, "plugin_object.confirm", id, "ok")
	flashRedirect(w, r, objectsURL(kind), "ok", "C'est confirmé. La tâche du plugin va en tenir compte.")
}

func (s *Server) handleObjectSync(w http.ResponseWriter, r *http.Request) {
	kind, ok := s.objectKind(w, r)
	if !ok {
		return
	}
	if kind.Job == nil {
		s.pageError(w, r, errors.WithStack(port.ErrNotFound))

		return
	}

	s.PluginJobs.Ask(kind.PluginID)
	s.audit(r, "plugin_object.sync", kind.PluginID, "ok")
	flashRedirect(w, r, objectsURL(kind), "ok", "La synchronisation va commencer.")
}
