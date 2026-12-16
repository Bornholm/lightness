package service

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

// KnowledgeSyncDelay is how long after a publication a source reads its
// workspace. The publications that follow within that time are read
// together.
const KnowledgeSyncDelay = 30 * time.Second

// Stable codes of a suspended source.
const (
	// KnowledgeSuspendedGone: the workspace is deleted, or no longer its
	// owner's.
	KnowledgeSuspendedGone = "workspace_gone"
	// KnowledgeSuspendedRefused: the owner may no longer open the
	// workspace, its location or the instance.
	KnowledgeSuspendedRefused = "access_withdrawn"
	// KnowledgeSuspendedUnavailable: the location of the workspace does
	// not answer, or is disabled.
	KnowledgeSuspendedUnavailable = "storage_unavailable"
	// KnowledgeLimitReached is no suspension: the source follows its
	// workspace, without the files beyond the limit of documents.
	KnowledgeLimitReached = "document_limit"
)

// errSourceUnreadable is a file of a workspace its owner can no longer read.
var errSourceUnreadable = errors.New("the workspace of the source cannot be read")

// Sources returns the sources of a base.
func (k *Knowledge) Sources(ctx context.Context, base *model.KnowledgeBase) ([]model.KnowledgeSource, error) {
	sources, err := k.Store.ListKnowledgeSources(ctx, base.ID)

	return sources, errors.WithStack(err)
}

// AddWorkspaceSource has a base follow a workspace of the principal, whole
// or below a folder. The principal owns the base, or administers it.
func (k *Knowledge) AddWorkspaceSource(ctx context.Context, principal *Principal, base *model.KnowledgeBase, workspaceID, prefix, suffixes string) (*model.KnowledgeSource, error) {
	if !k.Available() || k.Workspaces == nil {
		return nil, errors.WithStack(ErrKnowledgeUnavailable)
	}

	// The workspace must be one the principal opens now: their own.
	workspace, err := k.Workspaces.Get(ctx, principal, workspaceID)
	if errors.Is(err, port.ErrNotFound) {
		return nil, errors.WithStack(&KnowledgeInputError{Message: "Choisissez un de vos workspaces."})
	}
	if err != nil {
		return nil, err
	}

	prefix = strings.Trim(strings.TrimSpace(prefix), "/")
	if prefix != "" {
		if _, err := NormalizePath(prefix); err != nil {
			return nil, errors.WithStack(&KnowledgeInputError{Message: "Dossier refusé : donnez un chemin relatif, comme docs/procédures."})
		}
	}

	kept, err := k.suffixes(suffixes)
	if err != nil {
		return nil, err
	}

	now := k.now()

	source := &model.KnowledgeSource{
		BaseID: base.ID, Kind: model.KnowledgeSourceWorkspace, OwnerID: principal.User.ID,
		WorkspaceID: workspace.ID, Prefix: prefix, Suffixes: kept, State: model.KnowledgeSourceReady,
		SyncAfter: &now, CreatedAt: now, UpdatedAt: now,
	}

	if err := k.Store.CreateKnowledgeSource(ctx, source); err != nil {
		if errors.Is(err, port.ErrConflict) {
			return nil, errors.WithStack(&KnowledgeInputError{Message: "La base suit déjà ce dossier de ce workspace."})
		}

		return nil, errors.WithStack(err)
	}

	k.Wake()

	return source, nil
}

// suffixes reads a list of formats such as « md, .pdf », each one the
// engine reads.
func (k *Knowledge) suffixes(list string) ([]string, error) {
	var kept []string

	for field := range strings.FieldsFuncSeq(strings.ToLower(list), func(r rune) bool { return r == ',' || r == ' ' || r == ';' }) {
		suffix := "." + strings.TrimPrefix(field, ".")
		if !k.Engine.Supports("x" + suffix) {
			return nil, errors.WithStack(&KnowledgeInputError{Message: "Format refusé : " + suffix + ". Formats acceptés : " + strings.Join(k.Extensions(), ", ") + "."})
		}

		if !slices.Contains(kept, suffix) {
			kept = append(kept, suffix)
		}
	}

	return kept, nil
}

// source returns a workspace source of a base.
func (k *Knowledge) source(ctx context.Context, base *model.KnowledgeBase, sourceID string) (*model.KnowledgeSource, error) {
	source, err := k.Store.GetKnowledgeSource(ctx, sourceID)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	if source.BaseID != base.ID || source.Kind != model.KnowledgeSourceWorkspace {
		return nil, errors.WithStack(port.ErrNotFound)
	}

	return source, nil
}

// RemoveSource stops a base following a workspace. The documents it brought
// leave the base.
func (k *Knowledge) RemoveSource(ctx context.Context, base *model.KnowledgeBase, sourceID string) error {
	source, err := k.source(ctx, base, sourceID)
	if err != nil {
		return err
	}

	if err := k.Store.DeleteKnowledgeSource(ctx, source.ID, func(documentID, sha string) string {
		return KnowledgeSourceURL(base.ID, documentID, sha)
	}, k.now()); err != nil {
		return errors.WithStack(err)
	}

	k.Wake()

	return nil
}

// SyncNow has a source read its workspace without waiting.
func (k *Knowledge) SyncNow(ctx context.Context, base *model.KnowledgeBase, sourceID string) error {
	source, err := k.source(ctx, base, sourceID)
	if err != nil {
		return err
	}

	if err := k.Store.ScheduleKnowledgeSource(ctx, source.ID, k.now()); err != nil {
		return errors.WithStack(err)
	}

	k.Wake()

	return nil
}

// WorkspacePublished schedules the reading of a workspace by the sources
// that follow it. Workspaces calls it after each publication.
func (k *Knowledge) WorkspacePublished(ctx context.Context, workspaceID string) {
	if !k.Available() {
		return
	}

	if err := k.Store.ScheduleWorkspaceSources(ctx, workspaceID, k.now().Add(KnowledgeSyncDelay)); err != nil {
		slog.ErrorContext(ctx, "the knowledge sources of a workspace were not scheduled", slog.String("workspace", workspaceID), slog.Any("error", err))
	}
}

// suspension tells whether an error says the owner of a source lost the
// workspace, and why.
func suspension(err error) (string, bool) {
	var (
		forbidden   *ForbiddenError
		denied      *AccessDeniedError
		unavailable *UnavailableError
	)

	switch {
	case errors.Is(err, port.ErrNotFound):
		return KnowledgeSuspendedGone, true
	case errors.As(err, &forbidden), errors.As(err, &denied), errors.Is(err, ErrUnauthenticated):
		return KnowledgeSuspendedRefused, true
	case errors.As(err, &unavailable):
		return KnowledgeSuspendedUnavailable, true
	default:
		return "", false
	}
}

// ownWorkspace opens the workspace of a source with the rights its owner has
// now.
func (k *Knowledge) ownWorkspace(ctx context.Context, source *model.KnowledgeSource) (*Principal, *model.Workspace, error) {
	if k.Workspaces == nil || k.Principals == nil {
		return nil, nil, errors.New("workspace sources are not wired")
	}

	principal, err := k.Principals(ctx, source.OwnerID)
	if err != nil {
		return nil, nil, err
	}

	workspace, err := k.Workspaces.Get(ctx, principal, source.WorkspaceID)
	if err != nil {
		return nil, nil, err
	}

	return principal, workspace, nil
}

// follows tells whether a path of the workspace belongs to a source: below
// its folder, in a format the engine reads, and outside hidden folders such
// as .git or .design.
func (k *Knowledge) follows(source *model.KnowledgeSource, path string, entry model.FileEntry) bool {
	if entry.Dir || entry.Size > model.MaxKnowledgeFileBytes {
		return false
	}

	if source.Prefix != "" && !strings.HasPrefix(path, source.Prefix+"/") {
		return false
	}

	for segment := range strings.SplitSeq(path, "/") {
		if strings.HasPrefix(segment, ".") {
			return false
		}
	}

	if !k.Engine.Supports(path) {
		return false
	}

	if len(source.Suffixes) == 0 {
		return true
	}

	return slices.Contains(source.Suffixes, strings.ToLower(filepath.Ext(path)))
}

// sync reads the published revision of the workspace of a source: a file
// new or changed is queued for indexing, a file gone leaves the base. A
// source whose owner lost the workspace is suspended, and what it indexed
// stays searchable.
func (k *Knowledge) sync(ctx context.Context, source *model.KnowledgeSource) error {
	base, err := k.Store.GetKnowledgeBase(ctx, source.BaseID)
	if errors.Is(err, port.ErrNotFound) || (err == nil && base.Status != model.KnowledgeBaseActive) {
		return nil
	}
	if err != nil {
		return errors.WithStack(err)
	}

	_, workspace, err := k.ownWorkspace(ctx, source)
	if err != nil {
		reason, suspended := suspension(err)
		if !suspended {
			// Try again later: the database or the network failed.
			_ = k.Store.ScheduleKnowledgeSource(ctx, source.ID, k.now().Add(KnowledgeSyncDelay))

			return err
		}

		source.State, source.Reason, source.UpdatedAt = model.KnowledgeSourceSuspended, reason, k.now()
		k.audit(ctx, source, "suspended")

		return errors.WithStack(k.Store.SaveKnowledgeSource(ctx, source))
	}

	manifest, err := k.Workspaces.Manifest(ctx, workspace)
	if err != nil {
		return errors.WithStack(err)
	}

	documents, err := k.Store.ListSourceDocuments(ctx, source.ID)
	if err != nil {
		return errors.WithStack(err)
	}

	reason := ""
	followed := map[string]bool{}

	for _, path := range SortedPaths(manifest) {
		entry := manifest[path]
		if !k.follows(source, path, entry) {
			continue
		}

		followed[path] = true

		_, err := k.Store.PutKnowledgeDocument(ctx, &model.KnowledgeDocument{
			BaseID: base.ID, SourceID: source.ID, Path: path, PendingSHA256: entry.SHA256, PendingSize: entry.Size,
		}, model.MaxKnowledgeDocuments, k.now())

		switch {
		case errors.Is(err, port.ErrLimitReached):
			reason = KnowledgeLimitReached
		case err != nil:
			return errors.WithStack(err)
		}
	}

	for _, document := range documents {
		if followed[document.Path] {
			continue
		}

		if err := k.Store.RemoveKnowledgeDocument(ctx, document.ID, k.purgeDocument(&document)); err != nil && !errors.Is(err, port.ErrNotFound) {
			return errors.WithStack(err)
		}
	}

	source.Revision, source.State, source.Reason, source.UpdatedAt = workspace.Revision, model.KnowledgeSourceReady, reason, k.now()
	if err := k.Store.SaveKnowledgeSource(ctx, source); err != nil {
		return errors.WithStack(err)
	}

	k.audit(ctx, source, "ok")
	k.Wake()

	return nil
}

func (k *Knowledge) audit(ctx context.Context, source *model.KnowledgeSource, status string) {
	if k.Audit == nil {
		return
	}

	_ = k.Audit.AppendAudit(ctx, &model.AuditEntry{
		Actor: source.OwnerID, WorkspaceID: source.WorkspaceID, Action: "knowledge.sync",
		Target: source.BaseID, Decision: "allowed", Status: status, StartedAt: k.now(),
	})
}

// workspaceBlob reads a version of a file of the workspace of a source, with
// the rights its owner has now. Objects are kept once written, so a version
// the workspace replaced since is still read.
func (k *Knowledge) workspaceBlob(ctx context.Context, source *model.KnowledgeSource, sha string) (io.ReadCloser, error) {
	principal, workspace, err := k.ownWorkspace(ctx, source)
	if err != nil {
		if _, lost := suspension(err); lost {
			return nil, errors.WithStack(errSourceUnreadable)
		}

		return nil, err
	}

	data, err := k.Workspaces.OpenRecordedBlob(ctx, principal, workspace.ID, sha, model.MaxKnowledgeFileBytes)
	if errors.Is(err, port.ErrNotFound) {
		return nil, errors.WithStack(errSourceUnreadable)
	}
	if err != nil {
		return nil, err
	}

	return io.NopCloser(bytes.NewReader(data)), nil
}
