package http

import (
	"net/http"

	"github.com/pkg/errors"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/http/view"
)

const definitionsPage = "/admin/definitions"

// definitionPages maps a kind of definition to the page that lists it.
var definitionPages = map[model.DefinitionKind]string{
	model.DefinitionTemplate:   "/admin/templates",
	model.DefinitionSkill:      "/admin/skills",
	model.DefinitionModule:     shellModulesPage,
	model.DefinitionCollection: collectionsPage,
	model.DefinitionExtension:  extensionsPage,
	model.DefinitionCommand:    "/admin/commands",
}

func (s *Server) mountDefinitions() {
	s.mux.Handle("GET "+definitionsPage, s.Admin(s.handleDefinitions))
	s.mux.Handle("POST "+definitionsPage+"/sync", s.Admin(s.handleDefinitionsSync))
	s.mux.Handle("POST "+definitionsPage+"/{kind}/{action}", s.Admin(s.handleDefinitionToggle))
}

// definitionsBanner says where the definitions come from and how the last
// synchronization went.
func (s *Server) definitionsBanner(r *http.Request) (view.DefinitionsBanner, error) {
	banner := view.DefinitionsBanner{}

	if s.Definitions == nil {
		return banner, nil
	}

	banner.Dir = s.Definitions.Dir

	last, err := s.Definitions.Store.LastDefinitionSync(r.Context())
	if err != nil && !errors.Is(err, port.ErrNotFound) {
		return banner, errors.WithStack(err)
	}

	banner.Last = last

	return banner, nil
}

// definitionStates returns, by key, what the directory of definitions says
// of the definitions of a kind. One without a state was made by hand.
func (s *Server) definitionStates(r *http.Request, kind model.DefinitionKind) (map[string]view.DefinitionState, view.DefinitionsBanner, error) {
	banner, err := s.definitionsBanner(r)
	if err != nil || s.Definitions == nil {
		return nil, banner, err
	}

	entries, err := s.Definitions.Store.ListDefinitions(r.Context())
	if err != nil {
		return nil, banner, errors.WithStack(err)
	}

	states := map[string]view.DefinitionState{}

	for _, entry := range entries {
		if entry.Kind == kind {
			states[entry.Key] = view.DefinitionState{FromDir: true, Enabled: entry.Enabled}
		}
	}

	return states, banner, nil
}

// fromDefinitions refuses to remove by hand a definition that comes from the
// directory, and tells whether it answered.
func (s *Server) fromDefinitions(w http.ResponseWriter, r *http.Request, kind model.DefinitionKind, key, page string) bool {
	states, _, err := s.definitionStates(r, kind)
	if err != nil {
		s.pageError(w, r, err)

		return true
	}

	if !states[key].FromDir {
		return false
	}

	flashRedirect(w, r, page, "danger", "Cette définition vient du dossier des définitions : retirez-la du dossier, puis synchronisez.")

	return true
}

func (s *Server) handleDefinitions(w http.ResponseWriter, r *http.Request) {
	banner, err := s.definitionsBanner(r)
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	data := view.DefinitionsData{Page: s.Page(r, "Définitions", "definitions"), Definitions: banner}
	data.FlashKind, data.Flash = flash(r)

	render(w, r, http.StatusOK, view.Definitions(data))
}

func (s *Server) handleDefinitionsSync(w http.ResponseWriter, r *http.Request) {
	if !s.Definitions.Configured() {
		flashRedirect(w, r, definitionsPage, "danger", "Aucun dossier de définitions n'est configuré.")

		return
	}

	outcome, err := s.Definitions.Sync(r.Context())
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	if !outcome.OK {
		s.audit(r, "definitions.sync", s.Definitions.Dir, "refused")
		flashRedirect(w, r, definitionsPage, "danger", "Le dossier contient des erreurs : rien n'a été appliqué.")

		return
	}

	s.audit(r, "definitions.sync", s.Definitions.Dir, "ok")
	flashRedirect(w, r, definitionsPage, "ok", "Définitions appliquées. Une nouvelle définition arrive désactivée, sauf une extension que le dossier active.")
}

// handleDefinitionToggle turns a template, a skill or a collection of the
// directory on or off. A module and an extension hold their own state, on
// their page.
func (s *Server) handleDefinitionToggle(w http.ResponseWriter, r *http.Request) {
	kind, action, key := model.DefinitionKind(r.PathValue("kind")), r.PathValue("action"), r.PostFormValue("key")

	page, known := definitionPages[kind]
	if !known || kind == model.DefinitionModule || kind == model.DefinitionExtension || (action != "enable" && action != "disable") || s.Definitions == nil {
		http.NotFound(w, r)

		return
	}

	err := s.Definitions.Store.SetDefinitionEnabled(r.Context(), kind, key, action == "enable")

	switch {
	case errors.Is(err, port.ErrNotFound):
		flashRedirect(w, r, page, "danger", "Cette définition n'existe plus.")

		return
	case err != nil:
		s.pageError(w, r, err)

		return
	}

	s.audit(r, string(kind)+"."+action, key, "ok")

	if action == "enable" {
		flashRedirect(w, r, page, "ok", "« "+key+" » est activé.")

		return
	}

	flashRedirect(w, r, page, "ok", "« "+key+" » est désactivé.")
}
