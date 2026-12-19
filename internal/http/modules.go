package http

import (
	"bytes"
	"compress/gzip"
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
	s.mux.Handle("POST "+shellModulesPage+"/{action}", s.Admin(s.handleShellModuleAction))
}

func (s *Server) handleShellModuleCode(w http.ResponseWriter, r *http.Request) {
	code, err := s.ShellModules.Code(r.Context(), r.PathValue("digest"))
	if err != nil {
		http.NotFound(w, r)

		return
	}

	h := w.Header()
	// The archive of a base shares the address space of the code.
	wasm := bytes.HasPrefix(code, []byte("\x00asm"))
	if wasm {
		h.Set("Content-Type", "application/wasm")
	} else {
		h.Set("Content-Type", "application/octet-stream")
	}

	// The address names the content. A disabled or replaced module stops
	// being listed in the session, so a cached copy is never asked for.
	h.Set("Cache-Control", "private, max-age=31536000, immutable")
	h.Set("Vary", "Accept-Encoding")

	// WebAssembly shrinks to a quarter: 27 MB of amatl come as 7 MB, which a
	// phone feels. The archive of a base is gzipped already. Compressed as it
	// goes, at the fastest level: a module weighs up to 32 MB, and the browser
	// keeps it once fetched.
	if wasm && acceptsGzip(r.Header.Get("Accept-Encoding")) {
		h.Set("Content-Encoding", "gzip")

		writer, err := gzip.NewWriterLevel(w, gzip.BestSpeed)
		if err != nil {
			return
		}

		_, _ = writer.Write(code)
		_ = writer.Close()

		return
	}

	h.Set("Content-Length", strconv.Itoa(len(code)))

	_, _ = w.Write(code)
}

func (s *Server) handleShellModules(w http.ResponseWriter, r *http.Request) {
	modules, err := s.ShellModules.List(r.Context())
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	states, banner, err := s.definitionStates(r, model.DefinitionModule)
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	data := view.ShellModulesData{Page: s.Page(r, "Modules du shell", "modules"), Modules: modules, States: states, Definitions: banner}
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
		// Only a module installed by hand, before the directory of
		// definitions: one that comes from the directory leaves with it.
		if s.fromDefinitions(w, r, model.DefinitionModule, name, shellModulesPage) {
			return
		}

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
