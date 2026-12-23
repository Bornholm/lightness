package service

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/sdk/plugin/settings"
	"github.com/pkg/errors"
)

// Permitted returns the objects of a kind the principal may use now in a
// workspace: enabled, valid, and allowed by the policies. The choice of the
// user for the workspace is not applied: see Used.
func (o *PluginObjects) Permitted(ctx context.Context, principal *Principal, workspace *model.Workspace, kind PluginObjectKind) ([]PluginRunObject, error) {
	objects, err := o.Store.ListPluginObjects(ctx, kind.PluginID)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	var (
		permitted   []PluginRunObject
		family      = model.ObjectKind(kind.PluginID, kind.ID)
		restriction = Restriction(workspace)
	)

	// The policies name the objects of the instance one by one, and give the
	// right to have some of one's own.
	personal := kind.HasScope(settings.ScopePersonal) && principal.Policies.Evaluate(family, model.PersonalObjects, restriction).Allowed

	objects = slices.DeleteFunc(objects, func(object model.PluginObject) bool {
		if object.Type != kind.ID || !object.Enabled {
			return true
		}
		if object.OwnerID != "" {
			return !personal || object.OwnerID != principal.User.ID
		}

		return !principal.Policies.Evaluate(family, object.ID, restriction).Allowed
	})

	known := map[string]map[string]model.ReadLocation{}
	for _, object := range objects {
		if known[object.OwnerID] == nil {
			if known[object.OwnerID], err = o.locations(ctx, object.OwnerID); err != nil {
				return nil, err
			}
		}

		values, _, err := check(kind.ObjectType, json.RawMessage(object.Values), known[object.OwnerID])
		if err != nil {
			continue
		}

		permitted = append(permitted, PluginRunObject{ID: object.ID, Type: object.Type, Name: object.Name, Values: values, Personal: object.OwnerID != ""})
	}

	return permitted, nil
}

// Used returns the permitted objects the user leaves to the agent of a
// workspace.
func (o *PluginObjects) Used(ctx context.Context, principal *Principal, workspace *model.Workspace, kind PluginObjectKind) ([]PluginRunObject, error) {
	objects, err := o.Permitted(ctx, principal, workspace, kind)

	return slices.DeleteFunc(objects, func(object PluginRunObject) bool {
		return slices.Contains(workspace.ExcludedObjects, object.ID)
	}), err
}

// WorkspaceObjects are the objects of a kind a workspace may use.
type WorkspaceObjects struct {
	Kind    PluginObjectKind
	Objects []WorkspaceObject
}

// WorkspaceObject is an object the role allows, used by the agent or not.
type WorkspaceObject struct {
	ID   string
	Name string
	Used bool
	// Personal is set for an object of the user.
	Personal bool
}

// Choices lists what the user of a workspace may choose from. A kind without
// a permitted object is left out.
func (o *PluginObjects) Choices(ctx context.Context, principal *Principal, workspace *model.Workspace) ([]WorkspaceObjects, error) {
	var choices []WorkspaceObjects

	for _, kind := range o.Kinds() {
		permitted, err := o.Permitted(ctx, principal, workspace, kind)
		if err != nil {
			return nil, err
		}
		if len(permitted) == 0 {
			continue
		}

		choice := WorkspaceObjects{Kind: kind}
		for _, object := range permitted {
			choice.Objects = append(choice.Objects, WorkspaceObject{
				ID: object.ID, Name: object.Name, Used: !slices.Contains(workspace.ExcludedObjects, object.ID), Personal: object.Personal,
			})
		}
		choices = append(choices, choice)
	}

	return choices, nil
}

// ChooseObjects records what the agent of a workspace uses among the objects
// shown to the user. One that was not shown keeps its state: a new object is
// used until somebody takes it out.
func (w *Workspaces) ChooseObjects(ctx context.Context, principal *Principal, objects *PluginObjects, workspaceID string, shown, used []string) error {
	workspace, err := w.Get(ctx, principal, workspaceID)
	if err != nil {
		return err
	}

	choices, err := objects.Choices(ctx, principal, workspace)
	if err != nil {
		return err
	}

	excluded := slices.Clone(workspace.ExcludedObjects)
	for _, choice := range choices {
		for _, object := range choice.Objects {
			if !slices.Contains(shown, object.ID) {
				continue
			}

			excluded = slices.DeleteFunc(excluded, func(id string) bool { return id == object.ID })
			if !slices.Contains(used, object.ID) {
				excluded = append(excluded, object.ID)
			}
		}
	}

	return errors.WithStack(w.Store.ExcludeWorkspaceObjects(ctx, workspace.ID, excluded))
}

// toolObjects returns the objects one call of a tool may use, now. usable is
// false for a tool that works on objects when there is none.
func (c *Conversations) toolObjects(ctx context.Context, principal *Principal, workspace *model.Workspace, tool RemoteTool) (objects []PluginRunObject, usable bool, err error) {
	if tool.ObjectType == "" {
		return nil, true, nil
	}
	if c.Objects == nil {
		return nil, false, nil
	}

	kind, err := c.Objects.Kind(tool.Plugin, tool.ObjectType)
	if errors.Is(err, port.ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}

	objects, err = c.Objects.Used(ctx, principal, workspace, kind)

	return objects, len(objects) > 0, err
}

const (
	// maxNamedObjects bounds the objects the description of a tool names.
	maxNamedObjects = 30
	// maxAgentText bounds what it says of each.
	maxAgentText = 300
)

// describeObjects tells the model what a tool can work on, and what each
// object is for when the type says which field tells it.
func describeObjects(description, field string, objects []PluginRunObject) string {
	if len(objects) == 0 {
		return description
	}

	var out strings.Builder
	out.WriteString(description + "\n\nAvailable here:")

	for _, object := range objects[:min(len(objects), maxNamedObjects)] {
		out.WriteString("\n- " + strconv.Quote(object.Name))

		var values map[string]any
		if field == "" || json.Unmarshal(object.Values, &values) != nil {
			continue
		}
		if text, _ := values[field].(string); text != "" {
			runes := []rune(strings.Join(strings.Fields(text), " "))
			if len(runes) > maxAgentText {
				runes = append(runes[:maxAgentText-1], '…')
			}
			out.WriteString(": " + string(runes))
		}
	}

	if more := len(objects) - maxNamedObjects; more > 0 {
		out.WriteString("\n- and " + strconv.Itoa(more) + " more")
	}

	return out.String()
}

// agentField is the field of a type that tells the agent what an object is
// for, empty for none.
func (c *Conversations) agentField(tool RemoteTool) string {
	if tool.ObjectType == "" || c.Objects == nil {
		return ""
	}

	kind, err := c.Objects.Kind(tool.Plugin, tool.ObjectType)
	if err != nil {
		return ""
	}

	return kind.AgentField
}
