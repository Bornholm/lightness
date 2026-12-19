package http

import (
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"

	"github.com/pkg/errors"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/policy"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/internal/definitions"
)

// A module may read the collections of a kind, such as the configurations
// of amatl: the shell mounts each one the user may read below a directory,
// as a base. The page fetches the archive of a collection by its digest,
// before the first script that names the module.

// MaxModuleCollectionsBytes bounds what the collections a module reads hold
// together once unpacked. Past it, the next ones in the order of their keys
// are left out.
const MaxModuleCollectionsBytes = model.MaxShellModuleBaseBytes

func (s *Server) mountModuleCollections() {
	s.mux.Handle("GET /api/workspaces/{id}/shell-collections/{key}/{digest}", s.Authenticated(s.handleModuleCollection))
}

// mountableCollections returns the collections of a kind that the shell of
// the principal may mount: turned on by an administrator, and allowed by the
// policy in the family "Collections". Unlike the reading by an extension,
// it needs no extension: the module is the reader.
func mountableCollections(enabled []definitions.Collection, set policy.Set, restriction policy.Restriction, kind string) []definitions.Collection {
	return slices.DeleteFunc(slices.Clone(enabled), func(collection definitions.Collection) bool {
		return collection.Kind != kind || !set.Evaluate(model.ResourceCollection, collection.Key, restriction).Allowed
	})
}

// withModuleCollections lists, for each module of a session that reads
// collections, those the principal may read, with the digest of their
// archive. A collection that cannot be packed is left out and logged: the
// module runs without it.
func (s *Server) withModuleCollections(r *http.Request, view *service.SessionView) {
	if !slices.ContainsFunc(view.ShellModules, func(module service.ShellModuleView) bool { return module.CollectionsKind != "" }) {
		return
	}

	// Read once for every module.
	enabled, err := s.enabledCollections(r)
	if err != nil {
		slog.ErrorContext(r.Context(), "collections of the modules unavailable", slog.Any("error", err))

		return
	}

	keys := make([]string, 0, len(enabled))
	for _, collection := range enabled {
		keys = append(keys, collection.Key)
	}

	// The archives of the collections turned off leave the cache.
	s.Definitions.Archives.Retain(s.Definitions.Dir, keys)

	set := PrincipalFrom(r.Context()).Policies
	restriction := service.Restriction(view.Workspace)

	for i := range view.ShellModules {
		module := &view.ShellModules[i]
		if module.CollectionsKind == "" {
			continue
		}

		var unpacked int64

		for _, collection := range mountableCollections(enabled, set, restriction, module.CollectionsKind) {
			archive, err := s.Definitions.Archives.Archive(s.Definitions.Dir, collection.Key)
			if err != nil {
				slog.WarnContext(r.Context(), "collection left out of the shell", slog.String("collection", collection.Key), slog.String("error", err.Error()))

				continue
			}

			// The shell holds every base in memory: the collections of a
			// module weigh together what one base may weigh.
			if unpacked+archive.Unpacked > MaxModuleCollectionsBytes {
				slog.WarnContext(r.Context(), "collection left out of the shell", slog.String("collection", collection.Key), slog.String("error", "the collections of the module weigh too much together"))

				continue
			}

			unpacked += archive.Unpacked

			module.Collections = append(module.Collections, service.ModuleCollectionView{
				Key: collection.Key, Path: path.Join(module.CollectionsPath, collection.Key), SHA256: archive.SHA256,
				URL: "/api/workspaces/" + url.PathEscape(view.Workspace.ID) + "/shell-collections/" + url.PathEscape(collection.Key) + "/" + archive.SHA256,
			})
		}
	}
}

// handleModuleCollection serves the archive of a collection to the shell of
// a workspace, when a module the principal may run there reads its kind and
// the principal may read it. The address names the content: an archive
// that changed is another address.
func (s *Server) handleModuleCollection(w http.ResponseWriter, r *http.Request) {
	principal := PrincipalFrom(r.Context())
	key := r.PathValue("key")

	if s.Conversations == nil || !s.Definitions.Configured() {
		http.NotFound(w, r)

		return
	}

	workspace, err := s.Workspaces.Get(r.Context(), principal, r.PathValue("id"))
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	modules, err := s.Conversations.UsableModules(r.Context(), principal, workspace.ID)
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	enabled, err := s.enabledCollections(r)
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	restriction := service.Restriction(workspace)
	mountable := false

	for _, module := range modules {
		if module.CollectionsKind == "" {
			continue
		}

		collections := mountableCollections(enabled, principal.Policies, restriction, module.CollectionsKind)
		if slices.ContainsFunc(collections, func(collection definitions.Collection) bool { return collection.Key == key }) {
			mountable = true

			break
		}
	}

	// A collection the principal may not mount does not exist for them.
	if !mountable {
		http.NotFound(w, r)

		return
	}

	archive, err := s.Definitions.Archives.Archive(s.Definitions.Dir, key)
	if err != nil {
		if !errors.Is(err, definitions.ErrCollectionNotFound) {
			slog.WarnContext(r.Context(), "collection archive failed", slog.String("collection", key), slog.String("error", err.Error()))
		}

		http.NotFound(w, r)

		return
	}

	// The collection changed since the session listed it: the page asks
	// for the new digest at its next load.
	if archive.SHA256 != r.PathValue("digest") {
		http.NotFound(w, r)

		return
	}

	h := w.Header()
	h.Set("Content-Type", "application/gzip")
	h.Set("Content-Length", strconv.Itoa(len(archive.Data)))
	h.Set("Cache-Control", "private, max-age=31536000, immutable")
	h.Set("X-Content-Type-Options", "nosniff")

	_, _ = w.Write(archive.Data)
}
