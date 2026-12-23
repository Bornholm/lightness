package service

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/sdk/plugin/settings"
	"github.com/pkg/errors"
)

// PluginObjectKind is a type of object with the plugin that declares it.
type PluginObjectKind struct {
	PluginID string
	settings.ObjectType
	// Job is the job of the plugin, nil when it has none.
	Job *PluginJobInfo
}

// HasScope tells whether objects of this kind may live in a scope.
func (k PluginObjectKind) HasScope(scope settings.ObjectScope) bool {
	return slices.Contains(k.Scopes, scope)
}

// PluginObjectView is an object with where it stands.
type PluginObjectView struct {
	model.PluginObject
	// State is the zero value before the first report.
	State model.PluginObjectState
	// Invalid says why the plugin does not accept the object any more: it is
	// kept, and no job nor tool gets it. Nil for a valid one.
	Invalid *PluginObjectError
}

// PluginObjectInput is what the form of an object holds.
type PluginObjectInput struct {
	// ID is empty for a new object.
	ID      string
	Name    string
	Enabled bool
	// Values is a JSON object with the values of the fields.
	Values json.RawMessage
}

// PluginObjectError is an object the service refuses. Path names the field at
// fault, as settings.FieldError does, and is empty for the name.
type PluginObjectError struct {
	Path    string
	Code    settings.FaultCode
	Message string
}

func (e *PluginObjectError) Error() string { return "invalid object: " + e.Path + ": " + e.Message }

// The faults a type cannot find by itself.
const (
	FaultName     settings.FaultCode = "name"
	FaultLocation settings.FaultCode = "location"
)

const maxObjectName = 120

// PluginObjects keeps the objects people create for the plugins.
type PluginObjects struct {
	Store     port.PluginObjectStore
	Locations port.ReadLocationStore
	// Plugins lists the deployed plugins. Nil when the instance has none.
	Plugins func() []PluginStatus
	// Changed is told that the objects of a plugin changed. Optional.
	Changed func(pluginID string)
	Now     func() time.Time
}

func (o *PluginObjects) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}

	return time.Now()
}

func (o *PluginObjects) changed(pluginID string) {
	if o.Changed != nil {
		o.Changed(pluginID)
	}
}

// Kinds returns the types of objects the deployed plugins declare. A plugin
// unavailable for now keeps the types of its last description.
func (o *PluginObjects) Kinds() []PluginObjectKind {
	if o.Plugins == nil {
		return nil
	}

	var kinds []PluginObjectKind
	for _, plugin := range o.Plugins() {
		for _, t := range plugin.Objects {
			kinds = append(kinds, PluginObjectKind{PluginID: plugin.ID, ObjectType: t, Job: plugin.Job})
		}
	}

	return kinds
}

// Kind returns a type of object, or ErrNotFound.
func (o *PluginObjects) Kind(pluginID, objectType string) (PluginObjectKind, error) {
	for _, kind := range o.Kinds() {
		if kind.PluginID == pluginID && kind.ID == objectType {
			return kind, nil
		}
	}

	return PluginObjectKind{}, errors.WithStack(port.ErrNotFound)
}

// ListInstance returns the objects of a kind that belong to the instance.
func (o *PluginObjects) ListInstance(ctx context.Context, kind PluginObjectKind) ([]PluginObjectView, error) {
	objects, err := o.Store.ListPluginObjects(ctx, kind.PluginID)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	states, err := o.Store.PluginObjectStates(ctx, kind.PluginID)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	known, err := o.locations(ctx)
	if err != nil {
		return nil, err
	}

	views := []PluginObjectView{}
	for _, object := range objects {
		if object.Type != kind.ID || object.OwnerID != "" {
			continue
		}

		view := PluginObjectView{PluginObject: object, State: states[object.ID]}
		if _, _, err := check(kind.ObjectType, json.RawMessage(object.Values), known); err != nil {
			if !errors.As(err, &view.Invalid) {
				return nil, err
			}
		}
		views = append(views, view)
	}

	return views, nil
}

// GetInstance returns an object of a kind that belongs to the instance. One of
// another kind or of a user is ErrNotFound.
func (o *PluginObjects) GetInstance(ctx context.Context, kind PluginObjectKind, id string) (*model.PluginObject, error) {
	object, err := o.Store.GetPluginObject(ctx, id)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	if object.PluginID != kind.PluginID || object.Type != kind.ID || object.OwnerID != "" {
		return nil, errors.WithStack(port.ErrNotFound)
	}

	return object, nil
}

// SaveInstance creates or changes an object of the instance.
func (o *PluginObjects) SaveInstance(ctx context.Context, kind PluginObjectKind, input PluginObjectInput) (*model.PluginObject, error) {
	if !kind.HasScope(settings.ScopeInstance) {
		return nil, errors.WithStack(port.ErrNotFound)
	}

	now := o.now()
	object := &model.PluginObject{PluginID: kind.PluginID, Type: kind.ID, CreatedAt: now}

	if input.ID != "" {
		existing, err := o.GetInstance(ctx, kind, input.ID)
		if err != nil {
			return nil, err
		}
		object = existing
	}

	name, values, _, err := o.checkInput(ctx, kind, input)
	if err != nil {
		return nil, err
	}

	object.Name, object.Values = name, string(values)
	object.Enabled, object.UpdatedAt = input.Enabled, now

	if err := o.Store.SavePluginObject(ctx, object); err != nil {
		return nil, errors.WithStack(err)
	}

	o.changed(kind.PluginID)

	return object, nil
}

func (o *PluginObjects) checkInput(ctx context.Context, kind PluginObjectKind, input PluginObjectInput) (string, json.RawMessage, []string, error) {
	name := strings.TrimSpace(input.Name)
	if name == "" || utf8.RuneCountInString(name) > maxObjectName || strings.ContainsFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "", nil, nil, errors.WithStack(&PluginObjectError{Code: FaultName, Message: "a name of 1 to 120 characters is required"})
	}

	known, err := o.locations(ctx)
	if err != nil {
		return "", nil, nil, err
	}

	values, locations, err := check(kind.ObjectType, input.Values, known)
	if err != nil {
		return "", nil, nil, err
	}

	return name, values, locations, nil
}

// locations returns the locations of the instance, by ID.
func (o *PluginObjects) locations(ctx context.Context) (map[string]model.ReadLocation, error) {
	locations, err := o.Locations.ListReadLocations(ctx)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	known := make(map[string]model.ReadLocation, len(locations))
	for _, location := range locations {
		known[location.ID] = location
	}

	return known, nil
}

// check normalizes the values of an object and refuses a location that does
// not exist.
func check(t settings.ObjectType, values json.RawMessage, known map[string]model.ReadLocation) (json.RawMessage, []string, error) {
	normalized, locations, err := settings.NormalizeObject(t, values)

	var field *settings.FieldError
	if errors.As(err, &field) {
		return nil, nil, errors.WithStack(&PluginObjectError{Path: field.Path, Code: field.Code, Message: field.Message})
	}
	if err != nil {
		return nil, nil, errors.WithStack(&PluginObjectError{Code: settings.FaultInvalid, Message: err.Error()})
	}

	for _, id := range locations {
		if _, ok := known[id]; !ok {
			return nil, nil, errors.WithStack(&PluginObjectError{Code: FaultLocation, Message: "a location of this object does not exist"})
		}
	}

	return normalized, locations, nil
}

// DeleteInstance removes an object of the instance. The next job deletes what
// the plugin keeps for it.
func (o *PluginObjects) DeleteInstance(ctx context.Context, kind PluginObjectKind, id string) error {
	object, err := o.GetInstance(ctx, kind, id)
	if err != nil {
		return err
	}

	if err := o.Store.DeletePluginObject(ctx, object.ID); err != nil {
		return errors.WithStack(err)
	}

	o.changed(kind.PluginID)

	return nil
}

// ConfirmInstance accepts what the plugin asks about an object. It returns
// ErrConflict when it asks for something else by now.
func (o *PluginObjects) ConfirmInstance(ctx context.Context, kind PluginObjectKind, id, key string) error {
	object, err := o.GetInstance(ctx, kind, id)
	if err != nil {
		return err
	}

	if err := o.Store.ConfirmPluginObject(ctx, object.ID, key); err != nil {
		return errors.WithStack(err)
	}

	o.changed(kind.PluginID)

	return nil
}

// UsingLocation returns the objects that name a read-only location, the ones
// of removed plugins included: it cannot go away under them.
func (o *PluginObjects) UsingLocation(ctx context.Context, locationID string) ([]model.PluginObject, error) {
	objects, err := o.Store.ListAllPluginObjects(ctx)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	using := []model.PluginObject{}
	for _, object := range objects {
		var values any
		// The type may be unknown by now: any text equal to the ID counts.
		if json.Unmarshal([]byte(object.Values), &values) == nil && mentions(values, locationID) {
			using = append(using, object)
		}
	}

	return using, nil
}

func mentions(value any, text string) bool {
	switch value := value.(type) {
	case string:
		return value == text
	case []any:
		return slices.ContainsFunc(value, func(v any) bool { return mentions(v, text) })
	case map[string]any:
		for _, v := range value {
			if mentions(v, text) {
				return true
			}
		}
	}

	return false
}

// PluginRunObject is an object as a plugin gets it.
type PluginRunObject struct {
	ID        string
	Type      string
	Name      string
	Values    json.RawMessage
	Confirmed string
}

// active returns the objects a job of a plugin gets, enabled and valid, with
// the locations they name.
func (o *PluginObjects) active(ctx context.Context, plugin PluginStatus) ([]PluginRunObject, []model.ReadLocation, error) {
	objects, err := o.Store.ListPluginObjects(ctx, plugin.ID)
	if err != nil {
		return nil, nil, errors.WithStack(err)
	}

	states, err := o.Store.PluginObjectStates(ctx, plugin.ID)
	if err != nil {
		return nil, nil, errors.WithStack(err)
	}

	known, err := o.locations(ctx)
	if err != nil {
		return nil, nil, err
	}

	types := map[string]settings.ObjectType{}
	for _, t := range plugin.Objects {
		types[t.ID] = t
	}

	var active []PluginRunObject
	used := map[string]bool{}

	for _, object := range objects {
		t, ok := types[object.Type]
		// Objects of users come with their own locations, later.
		if !ok || !object.Enabled || object.OwnerID != "" {
			continue
		}

		values, locations, err := check(t, json.RawMessage(object.Values), known)
		if err != nil {
			continue
		}
		for _, id := range locations {
			used[id] = true
		}

		active = append(active, PluginRunObject{
			ID: object.ID, Type: object.Type, Name: object.Name, Values: values, Confirmed: states[object.ID].Confirmed,
		})
	}

	var locations []model.ReadLocation
	for id, location := range known {
		if used[id] {
			locations = append(locations, location)
		}
	}
	slices.SortFunc(locations, func(a, b model.ReadLocation) int { return strings.Compare(a.ID, b.ID) })

	return active, locations, nil
}
