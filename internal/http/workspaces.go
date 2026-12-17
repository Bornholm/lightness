package http

import (
	"archive/zip"
	"context"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/pkg/errors"
)

func (s *Server) mountWorkspaces() {
	s.mux.Handle("GET /api/storages", s.Authenticated(s.handleStorageList))
	s.mux.Handle("GET /api/templates", s.Authenticated(s.handleTemplateList))

	s.mux.Handle("GET /api/workspaces", s.Authenticated(s.handleWorkspaceList))
	s.mux.Handle("POST /api/workspaces", s.Authenticated(s.handleWorkspaceCreate))
	s.mux.Handle("GET /api/workspaces/{id}", s.Authenticated(s.handleWorkspaceGet))
	s.mux.Handle("PATCH /api/workspaces/{id}", s.Authenticated(s.handleWorkspacePatch))
	s.mux.Handle("DELETE /api/workspaces/{id}", s.Authenticated(s.handleWorkspaceDelete))
	s.mux.Handle("POST /api/workspaces/{id}/lease", s.Authenticated(s.handleLease))
	s.mux.Handle("PUT /api/workspaces/{id}/blobs/{sha}", s.Authenticated(s.handleBlobPut))
	s.mux.Handle("GET /api/workspaces/{id}/blobs/{sha}", s.Authenticated(s.handleBlobGet))
	s.mux.Handle("POST /api/workspaces/{id}/commits", s.Authenticated(s.handleCommit))
	s.mux.Handle("POST /api/workspaces/{id}/sync", s.Authenticated(s.handleSync))
	s.mux.Handle("GET /api/workspaces/{id}/export.zip", s.Authenticated(s.handleExport))
}

type workspaceJSON struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	StorageID       string `json:"storage_id"`
	Revision        int    `json:"revision"`
	ModelID         string `json:"model_id"`
	TemplateKey     string `json:"template_key,omitempty"`
	TemplateVersion int    `json:"template_version,omitempty"`
	UsedBytes       int64  `json:"used_bytes"`
	UpdatedAt       string `json:"updated_at"`
	// Folder is where the workspace lives in its location.
	Folder string `json:"folder,omitempty"`
	// Synced tells that the files of the folder come back with a
	// synchronisation.
	Synced bool `json:"synced,omitempty"`
}

func toWorkspaceJSON(w *model.Workspace) workspaceJSON {
	return workspaceJSON{
		ID: w.ID, Name: w.Name, StorageID: w.StorageID, Revision: w.Revision, ModelID: w.ModelID,
		TemplateKey: w.TemplateKey, TemplateVersion: w.TemplateVersion, UsedBytes: w.UsedBytes,
		UpdatedAt: w.UpdatedAt.UTC().Format("2006-01-02T15:04:05Z"), Folder: w.FolderName(),
	}
}

// allowedStorages returns the enabled locations the principal may use.
func (s *Server) allowedStorages(r *http.Request) ([]model.StorageLocation, error) {
	principal := PrincipalFrom(r.Context())

	all, err := s.WorkspaceStore.ListStorages(r.Context())
	if err != nil {
		return nil, errors.WithStack(err)
	}

	allowed := make([]model.StorageLocation, 0, len(all))
	for _, location := range all {
		if location.Enabled && principal.Policies.Evaluate(model.ResourceStorage, location.ID, nil).Allowed {
			allowed = append(allowed, location)
		}
	}

	return allowed, nil
}

// personalAllowed tells whether the principal may use personal locations
// on this instance.
func (s *Server) personalAllowed(r *http.Request) bool {
	if s.PersonalStorages == nil || s.PersonalStorages.Available(r.Context()) != nil {
		return false
	}

	return s.PersonalStorages.Allowed(PrincipalFrom(r.Context())).Allowed
}

// usablePersonalStorages returns the enabled personal locations of the
// principal, when they may use them.
func (s *Server) usablePersonalStorages(r *http.Request) ([]model.StorageLocation, error) {
	if !s.personalAllowed(r) {
		return nil, nil
	}

	all, err := s.PersonalStorages.List(r.Context(), PrincipalFrom(r.Context()))
	if err != nil {
		return nil, errors.WithStack(err)
	}

	usable := make([]model.StorageLocation, 0, len(all))
	for _, location := range all {
		if location.Enabled {
			usable = append(usable, location)
		}
	}

	return usable, nil
}

// allowedTemplates returns the published templates the principal may use.
func (s *Server) allowedTemplates(r *http.Request) ([]model.WorkspaceTemplate, error) {
	principal := PrincipalFrom(r.Context())

	all, err := s.WorkspaceStore.ListTemplates(r.Context())
	if err != nil {
		return nil, errors.WithStack(err)
	}

	// A template of the directory of definitions nobody turned on is not
	// offered, whatever the policies say.
	disabled, err := s.WorkspaceStore.DefinitionsDisabled(r.Context(), model.DefinitionTemplate)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	allowed := make([]model.WorkspaceTemplate, 0, len(all))
	for _, template := range all {
		if !disabled[template.Key] && principal.Policies.Evaluate(model.ResourceTemplate, template.Key, nil).Allowed {
			allowed = append(allowed, template)
		}
	}

	return allowed, nil
}

func (s *Server) handleStorageList(w http.ResponseWriter, r *http.Request) {
	locations, err := s.allowedStorages(r)
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	personal, err := s.usablePersonalStorages(r)
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	// Only what a user needs to choose: no kind, no configuration.
	type item struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Personal bool   `json:"personal,omitempty"`
	}

	items := make([]item, 0, len(locations)+len(personal))
	for _, location := range locations {
		items = append(items, item{ID: location.ID, Name: location.Name})
	}

	for _, location := range personal {
		items = append(items, item{ID: location.ID, Name: location.Name, Personal: true})
	}

	WriteJSON(w, http.StatusOK, map[string]any{"storages": items})
}

func (s *Server) handleTemplateList(w http.ResponseWriter, r *http.Request) {
	templates, err := s.allowedTemplates(r)
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	type item struct {
		Key         string `json:"key"`
		Name        string `json:"name"`
		Version     int    `json:"version"`
		Description string `json:"description"`
	}

	items := make([]item, 0, len(templates))
	for _, template := range templates {
		items = append(items, item{Key: template.Key, Name: template.Name, Version: template.Version, Description: template.Spec.Description})
	}

	WriteJSON(w, http.StatusOK, map[string]any{"templates": items})
}

func (s *Server) handleWorkspaceList(w http.ResponseWriter, r *http.Request) {
	workspaces, err := s.Workspaces.List(r.Context(), PrincipalFrom(r.Context()))
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	// One read of a location for all its workspaces.
	readable := map[string]bool{}
	for i := range workspaces {
		if id := workspaces[i].StorageID; workspaces[i].FolderName() != "" {
			if _, seen := readable[id]; !seen {
				location, err := s.WorkspaceStore.GetStorage(r.Context(), id)
				readable[id] = err == nil && location.ReadableFiles
			}
		}
	}

	items := make([]workspaceJSON, 0, len(workspaces))
	for i := range workspaces {
		item := toWorkspaceJSON(&workspaces[i])
		item.Synced = item.Folder != "" && readable[workspaces[i].StorageID]
		items = append(items, item)
	}

	WriteJSON(w, http.StatusOK, map[string]any{"workspaces": items})
}

func (s *Server) handleWorkspaceCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name        string `json:"name"`
		StorageID   string `json:"storage_id"`
		TemplateKey string `json:"template_key"`
		ModelID     string `json:"model_id"`
		// Folder is the sub-folder of the location that receives the
		// folder of the workspace.
		Folder string `json:"folder"`
	}
	if err := DecodeJSON(w, r, 64<<10, &req); err != nil {
		s.WriteError(w, r, err)

		return
	}

	created, err := s.Workspaces.Create(r.Context(), PrincipalFrom(r.Context()), service.CreateRequest{
		Name: req.Name, StorageID: req.StorageID, TemplateKey: req.TemplateKey, ModelID: req.ModelID, Folder: req.Folder,
	})
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	WriteJSON(w, http.StatusCreated, map[string]any{
		"workspace": s.describeWorkspace(r.Context(), created.Workspace),
		"omitted":   created.Omitted,
	})
}

func (s *Server) handleWorkspaceGet(w http.ResponseWriter, r *http.Request) {
	workspace, err := s.Workspaces.Get(r.Context(), PrincipalFrom(r.Context()), r.PathValue("id"))
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	manifest, err := s.Workspaces.Manifest(r.Context(), workspace)
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	WriteJSON(w, http.StatusOK, map[string]any{"workspace": s.describeWorkspace(r.Context(), workspace), "manifest": manifest})
}

// describeWorkspace is the JSON of a workspace, with whether its folder is
// synchronised.
func (s *Server) describeWorkspace(ctx context.Context, workspace *model.Workspace) workspaceJSON {
	described := toWorkspaceJSON(workspace)
	if described.Folder != "" {
		if location, err := s.WorkspaceStore.GetStorage(ctx, workspace.StorageID); err == nil {
			described.Synced = location.ReadableFiles
		}
	}

	return described
}

// handleSync reads what changed in the folder of a workspace, for the
// browser to apply and publish.
func (s *Server) handleSync(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Holder          string `json:"holder"`
		LeaseEpoch      int64  `json:"lease_epoch"`
		ConfirmRemovals bool   `json:"confirm_removals"`
	}
	if err := DecodeJSON(w, r, 4<<10, &req); err != nil {
		s.WriteError(w, r, err)

		return
	}

	result, err := s.Workspaces.SyncFolder(r.Context(), PrincipalFrom(r.Context()), r.PathValue("id"), req.Holder, req.LeaseEpoch, req.ConfirmRemovals)
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	WriteJSON(w, http.StatusOK, result)
}

func (s *Server) handleWorkspacePatch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name    *string `json:"name"`
		ModelID *string `json:"model_id"`
	}
	if err := DecodeJSON(w, r, 64<<10, &req); err != nil {
		s.WriteError(w, r, err)

		return
	}

	principal := PrincipalFrom(r.Context())
	id := r.PathValue("id")

	workspace, err := s.Workspaces.Get(r.Context(), principal, id)
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	// Both changes are checked before either is written: a refused model
	// must not leave the workspace renamed behind an error.
	if req.ModelID != nil && req.Name != nil {
		decision := principal.Policies.Evaluate(model.ResourceModel, *req.ModelID, service.Restriction(workspace))
		if !decision.Allowed {
			s.WriteError(w, r, &service.ModelNotAllowedError{ModelID: *req.ModelID, Decision: decision})

			return
		}
	}

	if req.Name != nil {
		if workspace, err = s.Workspaces.Rename(r.Context(), principal, id, *req.Name); err != nil {
			s.WriteError(w, r, err)

			return
		}
	}

	if req.ModelID != nil {
		if workspace, err = s.Workspaces.SelectModel(r.Context(), principal, id, *req.ModelID); err != nil {
			s.WriteError(w, r, err)

			return
		}
	}

	WriteJSON(w, http.StatusOK, map[string]any{"workspace": s.describeWorkspace(r.Context(), workspace)})
}

func (s *Server) handleWorkspaceDelete(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ConfirmName string `json:"confirm_name"`
	}
	if err := DecodeJSON(w, r, 64<<10, &req); err != nil {
		s.WriteError(w, r, err)

		return
	}

	if err := s.Workspaces.Delete(r.Context(), PrincipalFrom(r.Context()), r.PathValue("id"), req.ConfirmName); err != nil {
		s.WriteError(w, r, err)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleLease(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Holder   string `json:"holder"`
		Takeover bool   `json:"takeover"`
	}
	if err := DecodeJSON(w, r, 64<<10, &req); err != nil {
		s.WriteError(w, r, err)

		return
	}

	principal := PrincipalFrom(r.Context())

	lease, err := s.Workspaces.AcquireLease(r.Context(), principal, r.PathValue("id"), req.Holder, req.Takeover)
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	if req.Takeover && lease.Writer {
		_ = s.Audit.AppendAudit(r.Context(), &model.AuditEntry{
			Actor: principal.User.ID, WorkspaceID: r.PathValue("id"), Action: "workspace.lease.takeover",
			Decision: "allowed", Status: "ok", StartedAt: s.Access.Clock(),
		})
	}

	WriteJSON(w, http.StatusOK, lease)
}

func (s *Server) handleBlobPut(w http.ResponseWriter, r *http.Request) {
	principal := PrincipalFrom(r.Context())

	// One byte over the limit is enough for the service to tell.
	body := http.MaxBytesReader(w, r.Body, principal.Policies.Limits().MaxFileBytes+1)

	if err := s.Workspaces.PutBlob(r.Context(), principal, r.PathValue("id"), r.PathValue("sha"), body); err != nil {
		s.WriteError(w, r, err)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleBlobGet(w http.ResponseWriter, r *http.Request) {
	reader, size, err := s.Workspaces.OpenBlob(r.Context(), PrincipalFrom(r.Context()), r.PathValue("id"), r.PathValue("sha"))
	if err != nil {
		s.WriteError(w, r, err)

		return
	}
	defer reader.Close()

	// A file is data, never a page: no sniffing, no rendering, and its own
	// sandbox should a browser open it directly.
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Length", strconv.FormatInt(size, 10))
	h.Set("Content-Disposition", "attachment")
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	h.Set("Cache-Control", "private, no-store")

	if _, err := io.Copy(w, reader); err != nil {
		slog.WarnContext(r.Context(), "blob download interrupted", slog.String("error", err.Error()))
	}
}

func (s *Server) handleCommit(w http.ResponseWriter, r *http.Request) {
	var batch model.Batch
	if err := DecodeJSON(w, r, 8<<20, &batch); err != nil {
		s.WriteError(w, r, err)

		return
	}

	committed, err := s.Workspaces.Commit(r.Context(), PrincipalFrom(r.Context()), r.PathValue("id"), batch)
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	WriteJSON(w, http.StatusOK, map[string]any{
		"revision": committed.Revision.Number,
		"replayed": committed.Replayed,
	})
}

// handleExport streams the published revision as a zip archive.
func (s *Server) handleExport(w http.ResponseWriter, r *http.Request) {
	principal := PrincipalFrom(r.Context())

	workspace, err := s.Workspaces.Get(r.Context(), principal, r.PathValue("id"))
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	manifest, err := s.Workspaces.Manifest(r.Context(), workspace)
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	// ?path= exports one folder, under its own name, rather than the whole
	// workspace.
	name, folder := "workspace-"+workspace.ID[:8], ""

	if raw := r.URL.Query().Get("path"); raw != "" {
		folder, err = service.NormalizePath(raw)
		if err == nil && !hasFolder(manifest, folder) {
			err = errors.WithStack(port.ErrNotFound)
		}
		if err != nil {
			s.WriteError(w, r, err)

			return
		}

		name = path.Base(folder)
	}

	h := w.Header()
	h.Set("Content-Type", "application/zip")
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name + ".zip"}))
	h.Set("Cache-Control", "private, no-store")

	archive := zip.NewWriter(w)
	defer func() { _ = archive.Close() }()

	for _, p := range service.SortedPaths(manifest) {
		name := p

		if folder != "" {
			if p != folder && !strings.HasPrefix(p, folder+"/") {
				continue
			}

			// The folder is the root of the archive.
			name = path.Base(folder) + strings.TrimPrefix(p, folder)
		}

		entry := manifest[p]

		if entry.Dir {
			if _, err := archive.Create(name + "/"); err != nil {
				return
			}

			continue
		}

		reader, _, err := s.Workspaces.OpenBlob(r.Context(), principal, workspace.ID, entry.SHA256)
		if err != nil {
			// The headers are gone: the archive is cut short rather than
			// completed with a wrong file.
			slog.ErrorContext(r.Context(), "export failed", slog.String("path", path.Base(p)), slog.Any("error", err))
			panic(http.ErrAbortHandler)
		}

		file, err := archive.Create(name)
		if err == nil {
			_, err = io.Copy(file, reader)
		}
		reader.Close()

		if err != nil {
			panic(http.ErrAbortHandler)
		}
	}
}

// hasFolder tells whether a folder is in a manifest: recorded, or implied by
// what it holds.
func hasFolder(manifest model.Manifest, folder string) bool {
	if entry, ok := manifest[folder]; ok {
		return entry.Dir
	}

	for p := range manifest {
		if strings.HasPrefix(p, folder+"/") {
			return true
		}
	}

	return false
}
