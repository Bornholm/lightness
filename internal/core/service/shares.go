package service

import (
	"context"
	"encoding/json"
	"io"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/pkg/errors"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
)

// maxShareTitle bounds the title of a shared conversation, in characters.
const maxShareTitle = 120

// ShareError is a refusal to share, in words for the user.
type ShareError struct {
	Code    string
	Message string
}

func (e *ShareError) Error() string { return e.Message }

// Shares makes the public links. A link opens a copy taken when it was made:
// what changes afterwards in the workspace is never published by surprise.
type Shares struct {
	Store         port.ShareStore
	Conversations port.ConversationStore
	Objects       *PluginObjects
	Workspaces    *Workspaces
	Access        *Access
	Now           func() time.Time
}

func (s *Shares) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}

	return time.Now()
}

// Allowed tells whether the policies let a principal share a kind of thing,
// from a workspace when there is one.
func (s *Shares) Allowed(principal *Principal, workspace *model.Workspace, kind model.ShareKind) bool {
	if s == nil {
		return false
	}

	decision := principal.Policies.Evaluate(model.ResourceShare, string(kind), nil)
	if workspace != nil {
		decision = principal.Policies.Evaluate(model.ResourceShare, string(kind), Restriction(workspace))
	}

	return decision.Allowed
}

// ShareRequest is what a user asks to share.
type ShareRequest struct {
	Kind model.ShareKind
	// Path is the file, and Title what heads a conversation.
	Path  string
	Title string
	Days  int
}

// ShareOptions is what the dialog that makes a link has to say.
type ShareOptions struct {
	MaxDays int
	// Restricted names the objects kept to some models the conversation holds
	// something of.
	Restricted []string
}

// Options returns what the dialog of a workspace says before a link is made.
func (s *Shares) Options(ctx context.Context, principal *Principal, workspaceID string) (*ShareOptions, error) {
	if _, err := s.Workspaces.Get(ctx, principal, workspaceID); err != nil {
		return nil, err
	}

	_, restricted, err := s.Objects.conversationObjects(ctx, workspaceID)

	return &ShareOptions{MaxDays: principal.Policies.Limits().ShareDays, Restricted: restricted}, err
}

// Create copies what the request names and returns its link.
func (s *Shares) Create(ctx context.Context, principal *Principal, workspaceID string, req ShareRequest) (*model.Share, error) {
	workspace, err := s.Workspaces.Get(ctx, principal, workspaceID)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(model.ShareKinds, req.Kind) {
		return nil, errors.Wrap(port.ErrInvalid, "unknown kind of share")
	}
	if decision := principal.Policies.Evaluate(model.ResourceShare, string(req.Kind), Restriction(workspace)); !decision.Allowed {
		return nil, errors.WithStack(&ForbiddenError{Kind: model.ResourceShare, ID: string(req.Kind), Decision: decision})
	}
	if req.Days < 1 || req.Days > principal.Policies.Limits().ShareDays {
		return nil, errors.WithStack(&ShareError{Code: "share_days", Message: "Cette durée dépasse ce que votre rôle permet."})
	}

	token, err := RandomToken()
	if err != nil {
		return nil, err
	}

	now := s.now()
	share := &model.Share{
		ID: uuid.NewString(), Token: token, OwnerID: principal.User.ID, WorkspaceID: workspace.ID, Kind: req.Kind,
		CreatedAt: now, ExpiresAt: now.AddDate(0, 0, req.Days),
	}

	var data []byte
	if req.Kind == model.ShareFile {
		share.Title = path.Base(req.Path)
		data, err = s.file(ctx, principal, workspace, req.Path)
	} else {
		share.Title = strings.Join(strings.Fields(req.Title), " ")
		if share.Title == "" || utf8.RuneCountInString(share.Title) > maxShareTitle {
			return nil, errors.WithStack(&ShareError{Code: "share_title", Message: "Donnez un titre de 120 caractères au plus."})
		}
		data, share.Objects, err = s.conversation(ctx, workspace.ID)
	}
	if err != nil {
		return nil, err
	}

	if len(data) > model.MaxShareBytes {
		return nil, tooLargeToShare()
	}
	share.Size = int64(len(data))

	err = s.Store.CreateShare(ctx, share, data, model.MaxUserShares, model.MaxUserShareBytes)
	if errors.Is(err, port.ErrConflict) {
		return nil, errors.WithStack(&ShareError{Code: "share_quota", Message: "Vous avez trop de partages en cours. Révoquez-en un dans « Mes partages »."})
	}
	if err != nil {
		return nil, errors.WithStack(err)
	}

	return share, nil
}

func tooLargeToShare() error {
	return errors.WithStack(&ShareError{Code: "share_size", Message: "C'est trop volumineux pour un partage : 16 Mio au plus."})
}

func (s *Shares) file(ctx context.Context, principal *Principal, workspace *model.Workspace, name string) ([]byte, error) {
	manifest, err := s.Workspaces.Manifest(ctx, workspace)
	if err != nil {
		return nil, err
	}

	entry, ok := manifest[name]
	if !ok || entry.Dir {
		return nil, errors.WithStack(&ShareError{Code: "share_file", Message: "Ce fichier n'est pas encore enregistré dans le workspace. Réessayez dans un instant."})
	}
	if entry.Size > model.MaxShareBytes {
		return nil, tooLargeToShare()
	}

	reader, _, err := s.Workspaces.OpenBlob(ctx, principal, workspace.ID, entry.SHA256)
	if err != nil {
		return nil, err
	}
	defer func() { _ = reader.Close() }()

	data, err := io.ReadAll(io.LimitReader(reader, model.MaxShareBytes+1))

	return data, errors.WithStack(err)
}

// conversation copies what the user and the agent said since the last reset.
// The calls of tools and their results stay out: they hold extracts of files
// nobody chose to show.
//
// A reset also drops the record of the objects the conversation read. The
// messages are read first, that record next, and the resets last: whatever
// happens in between, a message is only copied when the record that covers it
// was checked.
func (s *Shares) conversation(ctx context.Context, workspaceID string) ([]byte, []string, error) {
	messages, err := s.Conversations.ListMessages(ctx, workspaceID, 0)
	if err != nil {
		return nil, nil, errors.WithStack(err)
	}

	objects, restricted, err := s.Objects.conversationObjects(ctx, workspaceID)
	if err != nil {
		return nil, nil, err
	}
	if len(restricted) > 0 {
		return nil, nil, errors.WithStack(&ShareError{
			Code:    "share_restricted",
			Message: "Cette conversation a consulté « " + strings.Join(restricted, " », « ") + " », réservé à certains modèles. Elle ne peut pas être partagée.",
		})
	}

	compactions, err := s.Conversations.ListCommandCompactions(ctx, workspaceID)
	if err != nil {
		return nil, nil, errors.WithStack(err)
	}
	forgotten := 0
	for _, compaction := range compactions {
		if compaction.Strategy == model.CompactionReset {
			forgotten = max(forgotten, compaction.UpToSeq)
		}
	}

	shared := []model.SharedMessage{}
	for _, message := range messages {
		if message.Seq <= forgotten || message.Role != model.RoleUser && message.Role != model.RoleAssistant {
			continue
		}

		content := message.Content
		// What a command expands to may come from a tool.
		if message.Command != "" {
			content = message.Command
		}
		if strings.TrimSpace(content) != "" {
			shared = append(shared, model.SharedMessage{Role: message.Role, Content: content})
		}
	}
	if len(shared) == 0 {
		return nil, nil, errors.WithStack(&ShareError{Code: "share_empty", Message: "La conversation est vide."})
	}

	data, err := json.Marshal(shared)

	return data, objects, errors.WithStack(err)
}

// Open returns the share of an address and its copy, or port.ErrNotFound for
// anything that is not in force: an unknown or expired address, an owner who
// may not share any more, a conversation whose collection was restricted or deleted since.
// The answer is the same for all of them.
func (s *Shares) Open(ctx context.Context, token string) (*model.Share, []byte, error) {
	if token == "" {
		return nil, nil, notServed()
	}

	share, err := s.Store.ShareByToken(ctx, token, s.now())
	if err != nil {
		return nil, nil, errors.WithStack(err)
	}

	owner, err := s.Access.PrincipalFor(ctx, share.OwnerID)
	if err != nil {
		return nil, nil, noPreview(err)
	}
	if !s.Allowed(owner, nil, share.Kind) {
		return nil, nil, notServed()
	}

	if len(share.Objects) > 0 {
		if s.Objects == nil {
			return nil, nil, notServed()
		}

		objects, err := s.Objects.Store.GetPluginObjects(ctx, share.Objects)
		if err != nil {
			return nil, nil, errors.WithStack(err)
		}
		for _, id := range share.Objects {
			// A deleted one may have been restricted before: closed too.
			if object, ok := objects[id]; !ok || len(object.Models) > 0 {
				return nil, nil, notServed()
			}
		}
	}

	data, err := s.Store.ShareContent(ctx, share.ID)

	return share, data, errors.WithStack(err)
}

// List returns the shares in force of the principal.
func (s *Shares) List(ctx context.Context, principal *Principal) ([]model.Share, error) {
	shares, err := s.Store.ListShares(ctx, principal.User.ID, s.now())

	return shares, errors.WithStack(err)
}

// ListAll returns every share in force, for the administration.
func (s *Shares) ListAll(ctx context.Context) ([]model.Share, error) {
	shares, err := s.Store.ListShares(ctx, "", s.now())

	return shares, errors.WithStack(err)
}

// Revoke closes a link of the principal, whatever the policies say now.
func (s *Shares) Revoke(ctx context.Context, principal *Principal, id string) (*model.Share, error) {
	share, err := s.Store.DeleteShare(ctx, principal.User.ID, id)

	return share, errors.WithStack(err)
}

// RevokeAny closes the link of anybody, for the administration.
func (s *Shares) RevokeAny(ctx context.Context, id string) (*model.Share, error) {
	share, err := s.Store.DeleteShare(ctx, "", id)

	return share, errors.WithStack(err)
}
