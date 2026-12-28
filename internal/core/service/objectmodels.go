package service

import (
	"context"
	"slices"
	"strings"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

// An object may be kept to some models. The rule binds a workspace through the
// objects its agent uses, and through those whose content is still in the
// conversation: every model call sends the conversation again.

// ModelRule is what the objects of a workspace leave of its models.
type ModelRule struct {
	Objects []ModelRuleObject
}

// ModelRuleObject is an object that keeps a workspace to some models.
type ModelRuleObject struct {
	ID   string
	Name string
	// Held is set when the agent no longer uses the object, but the
	// conversation holds what it read there.
	Held   bool
	models []string
}

// Allows tells whether a model may read every object of the rule.
func (r ModelRule) Allows(modelID string) bool {
	for _, object := range r.Objects {
		if !model.Listed(model.ResourceModel, object.models, modelID) && !model.LinkGranted(model.ResourceModel, object.models, modelID) {
			return false
		}
	}

	return true
}

// Names returns the names of the objects of the rule.
func (r ModelRule) Names() []string {
	names := make([]string, 0, len(r.Objects))
	for _, object := range r.Objects {
		names = append(names, object.Name)
	}

	return names
}

// uses returns the objects whose content the conversation holds.
func (o *PluginObjects) uses(ctx context.Context, workspaceID string) ([]model.ObjectUse, error) {
	if o == nil {
		return nil, nil
	}

	uses, err := o.Store.ListObjectUses(ctx, workspaceID)

	return uses, errors.WithStack(err)
}

// ModelRule computes the rule of a workspace now. The rights of the user count
// for the objects in use only: losing one does not take its content out of the
// conversation.
func (o *PluginObjects) ModelRule(ctx context.Context, principal *Principal, workspace *model.Workspace) (ModelRule, error) {
	var rule ModelRule
	if o == nil {
		return rule, nil
	}

	for _, kind := range o.Kinds() {
		objects, err := o.Used(ctx, principal, workspace, kind)
		if err != nil {
			return rule, err
		}
		for _, object := range objects {
			if len(object.Models) > 0 {
				rule.Objects = append(rule.Objects, ModelRuleObject{ID: object.ID, Name: object.Name, models: object.Models})
			}
		}
	}

	uses, err := o.uses(ctx, workspace.ID)
	if err != nil || len(uses) == 0 {
		return rule, err
	}

	uses = slices.DeleteFunc(uses, func(use model.ObjectUse) bool {
		return slices.ContainsFunc(rule.Objects, func(object ModelRuleObject) bool { return object.ID == use.ObjectID })
	})
	if len(uses) == 0 {
		return rule, nil
	}

	ids := make([]string, 0, len(uses))
	for _, use := range uses {
		ids = append(ids, use.ObjectID)
	}
	objects, err := o.Store.GetPluginObjects(ctx, ids)
	if err != nil {
		return rule, errors.WithStack(err)
	}

	for _, use := range uses {
		// What the administrator says now counts, a restriction they lifted
		// included, and what they said last for an object they deleted since:
		// the store kept it with the use.
		held := ModelRuleObject{ID: use.ObjectID, Name: use.Name, Held: true, models: use.Models}
		if object, ok := objects[use.ObjectID]; ok {
			held.Name, held.models = object.Name, object.Models
		}
		if len(held.models) > 0 {
			rule.Objects = append(rule.Objects, held)
		}
	}

	return rule, nil
}

// conversationObjects returns the objects whose content a conversation holds,
// and the names of those kept to some models now.
func (o *PluginObjects) conversationObjects(ctx context.Context, workspaceID string) (ids, restricted []string, err error) {
	uses, err := o.uses(ctx, workspaceID)
	if err != nil || len(uses) == 0 {
		return nil, nil, err
	}

	for _, use := range uses {
		ids = append(ids, use.ObjectID)
	}
	objects, err := o.Store.GetPluginObjects(ctx, ids)
	if err != nil {
		return nil, nil, errors.WithStack(err)
	}

	for _, use := range uses {
		// As in ModelRule, the object as it is now, or as it was deleted.
		name, models := use.Name, use.Models
		if object, ok := objects[use.ObjectID]; ok {
			name, models = object.Name, object.Models
		}
		if len(models) > 0 {
			restricted = append(restricted, name)
		}
	}

	return ids, restricted, nil
}

// CheckModel returns a ModelNotAllowedError for a model the principal may not
// use in a workspace, by the policies or by the objects of the workspace.
func (o *PluginObjects) CheckModel(ctx context.Context, principal *Principal, workspace *model.Workspace, modelID string) error {
	decision := principal.Policies.Evaluate(model.ResourceModel, modelID, Restriction(workspace))
	if !decision.Allowed {
		return errors.WithStack(&ModelNotAllowedError{ModelID: modelID, Decision: decision})
	}

	rule, err := o.ModelRule(ctx, principal, workspace)
	if err != nil {
		return err
	}
	if !rule.Allows(modelID) {
		return errors.WithStack(&ModelNotAllowedError{ModelID: modelID, Decision: model.Decision{Reason: DecisionObjects}, Objects: rule.Names()})
	}

	return nil
}

// resolve clears a model for a call that sends the conversation of a
// workspace. Every such call goes through here.
func (c *Conversations) resolve(ctx context.Context, principal *Principal, workspace *model.Workspace, modelID string) (*Resolved, error) {
	if err := c.Objects.CheckModel(ctx, principal, workspace, modelID); err != nil {
		return nil, err
	}

	return c.LLM.Resolve(InConversation(ctx, workspace.ID), principal, modelID, Restriction(workspace))
}

// recordUses notes, before a tool runs, that the conversation is about to hold
// something of these objects. Each is noted, kept to some models or not: an
// administrator may restrict it later.
func (c *Conversations) recordUses(ctx context.Context, workspace *model.Workspace, objects []PluginRunObject) ([]model.ObjectUse, error) {
	if len(objects) == 0 {
		return nil, nil
	}

	uses := make([]model.ObjectUse, 0, len(objects))
	for _, object := range objects {
		uses = append(uses, model.ObjectUse{WorkspaceID: workspace.ID, ObjectID: object.ID, Name: object.Name, Models: object.Models, UsedAt: c.now()})
	}

	return uses, errors.WithStack(c.Objects.Store.RecordObjectUses(ctx, uses))
}

// ObjectsView is what the user of a workspace chooses from: the objects, and
// the models these leave.
type ObjectsView struct {
	Kinds  []WorkspaceObjects   `json:"-"`
	Rule   ModelRule            `json:"-"`
	Models []model.CatalogEntry `json:"models"`
}

func (c *Conversations) objectsView(ctx context.Context, principal *Principal, workspace *model.Workspace) (*ObjectsView, error) {
	view := &ObjectsView{}

	var err error
	if c.Objects != nil {
		if view.Kinds, err = c.Objects.Choices(ctx, principal, workspace); err != nil {
			return nil, err
		}
	}
	if view.Rule, err = c.Objects.ModelRule(ctx, principal, workspace); err != nil {
		return nil, err
	}

	view.Models, err = c.modelsFor(ctx, principal, workspace, view.Rule)

	return view, err
}

// modelsFor returns the catalog of the principal without the models a rule
// bars.
func (c *Conversations) modelsFor(ctx context.Context, principal *Principal, workspace *model.Workspace, rule ModelRule) ([]model.CatalogEntry, error) {
	models, err := c.LLM.Catalog(ctx, principal, Restriction(workspace))

	return slices.DeleteFunc(models, func(entry model.CatalogEntry) bool { return !rule.Allows(entry.ModelID) }), err
}

// WorkspaceObjects returns what the user of a workspace chooses from.
func (c *Conversations) WorkspaceObjects(ctx context.Context, principal *Principal, workspaceID string) (*model.Workspace, *ObjectsView, error) {
	workspace, err := c.Workspaces.Get(ctx, principal, workspaceID)
	if err != nil {
		return nil, nil, err
	}

	view, err := c.objectsView(ctx, principal, workspace)

	return workspace, view, err
}

// ChooseObjects records what the agent of a workspace uses among the objects
// shown to the user. One that was not shown keeps its state. It returns the
// workspace before and after.
//
// When the objects bar the model selected, the only model left replaces it.
// With several left, none is selected: the user picks. An object that would
// leave none is not turned on, and nothing changes.
func (c *Conversations) ChooseObjects(ctx context.Context, principal *Principal, workspaceID string, shown, used []string) (before, after *model.Workspace, err error) {
	if before, err = c.Workspaces.Get(ctx, principal, workspaceID); err != nil {
		return nil, nil, err
	}
	if c.Objects == nil {
		return nil, nil, errors.WithStack(port.ErrNotFound)
	}

	// A turn keeps the model it started with, and the objects it had.
	if err := c.idle(ctx, before.ID); err != nil {
		return nil, nil, err
	}

	choices, err := c.Objects.Choices(ctx, principal, before)
	if err != nil {
		return nil, nil, err
	}

	chosen := *before
	chosen.ExcludedObjects, chosen.IncludedObjects = slices.Clone(before.ExcludedObjects), slices.Clone(before.IncludedObjects)

	var restricting []string
	for _, choice := range choices {
		for _, object := range choice.Objects {
			if !slices.Contains(shown, object.ID) {
				continue
			}

			on := slices.Contains(used, object.ID)
			isObject := func(id string) bool { return id == object.ID }

			// Out of both lists first: what was said while the object had
			// another rule must not come back with that rule.
			chosen.IncludedObjects = slices.DeleteFunc(chosen.IncludedObjects, isObject)
			chosen.ExcludedObjects = slices.DeleteFunc(chosen.ExcludedObjects, isObject)

			if object.Restricted {
				if on {
					chosen.IncludedObjects = append(chosen.IncludedObjects, object.ID)
					if !object.Used {
						restricting = append(restricting, object.Name)
					}
				}

				continue
			}

			if !on {
				chosen.ExcludedObjects = append(chosen.ExcludedObjects, object.ID)
			}
		}
	}

	if err := c.fitModel(ctx, principal, &chosen, restricting); err != nil {
		return nil, nil, err
	}

	chosen.UpdatedAt = c.now()

	err = c.Workspaces.Store.ChooseWorkspaceObjects(ctx, before, &chosen)
	if errors.Is(err, port.ErrConflict) {
		return nil, nil, errors.WithStack(&TurnError{Code: TurnInProgress, Message: "Un tour vient de commencer, ou un autre onglet a changé ce choix. Réessayez."})
	}

	return before, &chosen, errors.WithStack(err)
}

// fitModel changes the model of a workspace its objects bar. restricting names
// the objects just turned on.
func (c *Conversations) fitModel(ctx context.Context, principal *Principal, workspace *model.Workspace, restricting []string) error {
	rule, err := c.Objects.ModelRule(ctx, principal, workspace)
	if err != nil {
		return err
	}
	// The catalog leaves out the models of a provider that does not answer:
	// a model the rule allows stays.
	if len(rule.Objects) == 0 || (workspace.ModelID != "" && rule.Allows(workspace.ModelID)) {
		return nil
	}

	left, err := c.modelsFor(ctx, principal, workspace, rule)
	if err != nil {
		return err
	}

	if len(left) == 0 && len(restricting) > 0 {
		return errors.WithStack(&TurnError{
			Code:    NoModelForObjects,
			Message: "Aucun modèle à votre disposition ne peut lire « " + strings.Join(rule.Names(), " », « ") + " ». Rien n'a changé.",
		})
	}

	workspace.ModelID = ""
	if len(left) == 1 && left[0].Linked && left[0].ModelID != model.DiscoveredID(left[0].ProviderID, model.DiscoveredLink) {
		workspace.ModelID = left[0].ModelID
	}

	return nil
}
