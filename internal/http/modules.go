package http

import (
	"io"
	"net/http"
	"strconv"

	"github.com/pkg/errors"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/internal/http/view"
)

const shellModulesPage = "/admin/modules"

func (s *Server) mountShellModules() {
	if s.ShellModules == nil {
		return
	}

	// The code of a module is what an administrator published for the
	// shell of every user: any signed-in user may fetch it, by digest.
	s.mux.Handle("GET /api/shell-modules/{digest}", s.Authenticated(s.handleShellModuleCode))

	s.mux.Handle("GET "+shellModulesPage, s.Admin(s.handleShellModules))
	s.mux.Handle("POST "+shellModulesPage, s.Admin(s.handleShellModuleInstall))
	s.mux.Handle("POST "+shellModulesPage+"/{action}", s.Admin(s.handleShellModuleAction))
}

func (s *Server) handleShellModuleCode(w http.ResponseWriter, r *http.Request) {
	code, err := s.ShellModules.Code(r.Context(), r.PathValue("digest"))
	if err != nil {
		http.NotFound(w, r)

		return
	}

	h := w.Header()
	h.Set("Content-Type", "application/wasm")
	// The address names the content. A disabled or replaced module stops
	// being listed in the session, so a cached copy is never asked for.
	h.Set("Cache-Control", "private, max-age=31536000, immutable")
	h.Set("Content-Length", strconv.Itoa(len(code)))

	_, _ = w.Write(code)
}

func (s *Server) handleShellModules(w http.ResponseWriter, r *http.Request) {
	modules, err := s.ShellModules.List(r.Context())
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	data := view.ShellModulesData{
		Page: s.Page(r, "Modules du shell", "modules"), Modules: modules,
		Max: model.MaxShellModules, MaxMiB: model.MaxShellModuleBytes >> 20,
	}
	data.FlashKind, data.Flash = flash(r)

	render(w, r, http.StatusOK, view.ShellModules(data))
}

func (s *Server) shellModuleError(w http.ResponseWriter, r *http.Request, err error) {
	var refused *service.ShellModuleError
	if errors.As(err, &refused) {
		flashRedirect(w, r, shellModulesPage, "danger", refused.Message)

		return
	}

	// Another administrator deleted it, or the page was stale.
	if errors.Is(err, port.ErrNotFound) {
		flashRedirect(w, r, shellModulesPage, "danger", "Ce module n'existe plus.")

		return
	}

	s.pageError(w, r, err)
}

func (s *Server) handleShellModuleInstall(w http.ResponseWriter, r *http.Request) {
	file, _, err := r.FormFile("module")
	if err != nil {
		flashRedirect(w, r, shellModulesPage, "danger", "Choisissez un module WebAssembly (.wasm).")

		return
	}
	defer func() { _ = file.Close() }()

	// One byte past the limit tells a module that is too large from one
	// that fits exactly.
	code, err := io.ReadAll(io.LimitReader(file, model.MaxShellModuleBytes+1))
	if err != nil {
		flashRedirect(w, r, shellModulesPage, "danger", "Le module n'a pas pu être lu.")

		return
	}

	module, err := s.ShellModules.Install(r.Context(), r.PostFormValue("name"), r.PostFormValue("description"), code)
	if err != nil {
		s.shellModuleError(w, r, err)

		return
	}

	s.audit(r, "shell_module.install", module.Name+"@"+module.SHA256[:12], "ok")
	flashRedirect(w, r, shellModulesPage, "ok", "Module « "+module.Name+" » installé. Les pages déjà ouvertes le reçoivent à leur prochain chargement.")
}

func (s *Server) handleShellModuleAction(w http.ResponseWriter, r *http.Request) {
	name, action := r.PostFormValue("name"), r.PathValue("action")

	var (
		err  error
		done string
	)

	switch action {
	case "enable":
		err, done = s.ShellModules.SetEnabled(r.Context(), name, true), "Module « "+name+" » activé."
	case "disable":
		err, done = s.ShellModules.SetEnabled(r.Context(), name, false), "Module « "+name+" » désactivé."
	case "delete":
		err, done = s.ShellModules.Delete(r.Context(), name), "Module « "+name+" » supprimé."
	default:
		http.NotFound(w, r)

		return
	}

	if err != nil {
		s.shellModuleError(w, r, err)

		return
	}

	s.audit(r, "shell_module."+action, name, "ok")
	flashRedirect(w, r, shellModulesPage, "ok", done)
}

// knownShellCommands feeds the policy form: the right to run the modules of
// a workspace, then the modules of the catalogue, which the wildcard covers.
func (s *Server) knownShellCommands(r *http.Request) ([]view.KnownResource, error) {
	known := []view.KnownResource{{ID: model.WasmCommand, Label: "Exécuter les modules WebAssembly du workspace"}}

	if s.ShellModules == nil {
		return known, nil
	}

	modules, err := s.ShellModules.List(r.Context())
	if err != nil {
		return nil, errors.WithStack(err)
	}

	for _, module := range modules {
		known = append(known, view.KnownResource{ID: module.Name, Label: "Module " + module.Name})
	}

	return known, nil
}
