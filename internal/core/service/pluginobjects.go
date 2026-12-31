package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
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
	// Settings is the family of settings of the plugin, nil without one.
	Settings *settings.Settings
}

// HasScope tells whether objects of this kind may live in a scope.
func (k PluginObjectKind) HasScope(scope settings.ObjectScope) bool {
	return slices.Contains(k.Scopes, scope)
}

// RequirePersonal refuses a principal whose policies do not let them make
// objects of this kind of their own.
func (k PluginObjectKind) RequirePersonal(principal *Principal) error {
	if !k.HasScope(settings.ScopePersonal) {
		return errors.WithStack(port.ErrNotFound)
	}

	return errors.WithStack(principal.Require(model.ObjectKind(k.PluginID, k.ID), model.PersonalObjects))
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
	// Restricted keeps an object of the instance to Models, which then names
	// one at least.
	Restricted bool
	Models     []string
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
	FaultTooMany  settings.FaultCode = "too_many_objects"
	FaultModels   settings.FaultCode = "models"
)

const maxObjectName = 120

// PluginObjects keeps the objects people create for the plugins.
type PluginObjects struct {
	Store     port.PluginObjectStore
	Locations port.ReadLocationStore
	// Plugins lists the deployed plugins. Nil when the instance has none.
	Plugins func() []PluginStatus
	// Principals gives the rights a user has now, for the objects of users.
	// Nil, the instance has only its own.
	Principals func(ctx context.Context, userID string) (*Principal, error)
	// Changed is told that the objects of a plugin changed, those of a user
	// when personal is set. Optional.
	Changed func(pluginID string, personal bool)
	Now     func() time.Time
}

func (o *PluginObjects) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}

	return time.Now()
}

func (o *PluginObjects) changed(pluginID, ownerID string) {
	if o.Changed != nil {
		o.Changed(pluginID, ownerID != "")
	}
}

// ChangedOwner says that what the objects of a user read changed, or those of
// every user when ownerID is empty: the plugins look again.
func (o *PluginObjects) ChangedOwner(ownerID string) {
	told := map[string]bool{}
	for _, kind := range o.PersonalKinds() {
		if !told[kind.PluginID] && o.Changed != nil {
			told[kind.PluginID] = true
			o.Changed(kind.PluginID, ownerID != "")
		}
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
			kinds = append(kinds, PluginObjectKind{PluginID: plugin.ID, ObjectType: t, Job: plugin.Job, Settings: plugin.Settings})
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

// PersonalKinds returns the types a user may have objects of.
func (o *PluginObjects) PersonalKinds() []PluginObjectKind {
	return slices.DeleteFunc(o.Kinds(), func(kind PluginObjectKind) bool { return !kind.HasScope(settings.ScopePersonal) })
}

// List returns the objects of a kind that belong to a user, or to the instance
// for an empty owner. It needs no right: a user who lost it still sees and
// deletes what they own.
func (o *PluginObjects) List(ctx context.Context, kind PluginObjectKind, ownerID string) ([]PluginObjectView, error) {
	objects, err := o.Store.ListPluginObjects(ctx, kind.PluginID)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	states, err := o.Store.PluginObjectStates(ctx, kind.PluginID)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	known, err := o.locations(ctx, ownerID)
	if err != nil {
		return nil, err
	}

	views := []PluginObjectView{}
	for _, object := range objects {
		if object.Type != kind.ID || object.OwnerID != ownerID {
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

// Get returns an object of a kind that belongs to a user, or to the instance
// for an empty owner. Any other one is ErrNotFound.
func (o *PluginObjects) Get(ctx context.Context, kind PluginObjectKind, ownerID, id string) (*model.PluginObject, error) {
	object, err := o.Store.GetPluginObject(ctx, id)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	if object.PluginID != kind.PluginID || object.Type != kind.ID || object.OwnerID != ownerID {
		return nil, errors.WithStack(port.ErrNotFound)
	}

	return object, nil
}

// owner checks that objects of a kind may belong to a user, or to the
// instance for an empty owner. It returns the user, nil for the instance.
func (o *PluginObjects) owner(ctx context.Context, kind PluginObjectKind, ownerID string) (*Principal, error) {
	if ownerID == "" {
		if !kind.HasScope(settings.ScopeInstance) {
			return nil, errors.WithStack(port.ErrNotFound)
		}

		return nil, nil
	}
	if o.Principals == nil {
		return nil, errors.WithStack(port.ErrNotFound)
	}

	principal, err := o.Principals(ctx, ownerID)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	return principal, kind.RequirePersonal(principal)
}

// maxPersonalObjects bounds the objects of one user for one plugin.
const maxPersonalObjects = 50

// Save creates or changes an object of a user, or of the instance for an empty
// owner. The caller checked who asks; the right of the owner is checked here.
func (o *PluginObjects) Save(ctx context.Context, kind PluginObjectKind, ownerID string, input PluginObjectInput) (*model.PluginObject, error) {
	if _, err := o.owner(ctx, kind, ownerID); err != nil {
		return nil, err
	}

	now := o.now()
	object := &model.PluginObject{PluginID: kind.PluginID, Type: kind.ID, OwnerID: ownerID, CreatedAt: now}

	if input.ID != "" {
		existing, err := o.Get(ctx, kind, ownerID, input.ID)
		if err != nil {
			return nil, err
		}
		object = existing
	}

	name, values, _, err := o.checkInput(ctx, kind, ownerID, input)
	if err != nil {
		return nil, err
	}

	object.Name, object.Values = name, string(values)
	object.Enabled, object.UpdatedAt = input.Enabled, now

	object.Models = nil
	if input.Restricted && ownerID == "" {
		// An empty list would open the object to every model.
		if len(input.Models) == 0 {
			return nil, errors.WithStack(&PluginObjectError{Path: "@models", Code: FaultModels, Message: "a restricted object names one model at least"})
		}
		object.Models = input.Models
	}

	if object.ID == "" && ownerID != "" {
		err = o.Store.CreateUserPluginObject(ctx, object, maxPersonalObjects)
	} else {
		err = o.Store.SavePluginObject(ctx, object)
	}
	if errors.Is(err, port.ErrLimitReached) {
		return nil, errors.WithStack(&PluginObjectError{Code: FaultTooMany, Message: "too many objects"})
	}
	if err != nil {
		return nil, errors.WithStack(err)
	}

	o.changed(kind.PluginID, ownerID)

	return object, nil
}

func (o *PluginObjects) checkInput(ctx context.Context, kind PluginObjectKind, ownerID string, input PluginObjectInput) (string, json.RawMessage, []string, error) {
	name := strings.TrimSpace(input.Name)
	if name == "" || utf8.RuneCountInString(name) > maxObjectName || strings.ContainsFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "", nil, nil, errors.WithStack(&PluginObjectError{Code: FaultName, Message: "a name of 1 to 120 characters is required"})
	}

	known, err := o.locations(ctx, ownerID)
	if err != nil {
		return "", nil, nil, err
	}

	values, locations, err := check(kind.ObjectType, input.Values, known)
	if err != nil {
		return "", nil, nil, err
	}

	return name, values, locations, nil
}

// locations returns the locations of a user, or of the instance for an empty
// owner, by ID. An object names only those of its owner.
func (o *PluginObjects) locations(ctx context.Context, ownerID string) (map[string]model.ReadLocation, error) {
	locations, err := o.Locations.ListReadLocations(ctx, ownerID)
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

// Delete removes an object of a user, or of the instance for an empty owner.
// The next job deletes what the plugin keeps for it.
func (o *PluginObjects) Delete(ctx context.Context, kind PluginObjectKind, ownerID, id string) error {
	object, err := o.Get(ctx, kind, ownerID, id)
	if err != nil {
		return err
	}

	if err := o.Store.DeletePluginObject(ctx, object.ID); err != nil {
		return errors.WithStack(err)
	}

	o.changed(kind.PluginID, ownerID)

	return nil
}

// Confirm accepts what the plugin asks about an object. It returns
// ErrConflict when it asks for something else by now.
func (o *PluginObjects) Confirm(ctx context.Context, kind PluginObjectKind, ownerID, id, key string) error {
	object, err := o.Get(ctx, kind, ownerID, id)
	if err != nil {
		return err
	}

	if err := o.Store.ConfirmPluginObject(ctx, object.ID, key); err != nil {
		return errors.WithStack(err)
	}

	o.changed(kind.PluginID, ownerID)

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
	// Models are the only models that may read the object, empty for all. A
	// plugin does not get them.
	Models []string
	// Personal is set for an object of a user. In a job, Group is then an
	// opaque name of its owner, and Settings what the policies give them.
	Personal bool
	Group    string
	Settings json.RawMessage
}

// personalGroup names a user to one plugin, without telling who it is.
func personalGroup(pluginID, ownerID string) string {
	sum := sha256.Sum256([]byte("lightness object group\x00" + pluginID + "\x00" + ownerID))

	return hex.EncodeToString(sum[:16])
}

// objectOwner is what a run needs to know of the owner of some objects.
type objectOwner struct {
	// principal is nil for the instance, and refused is set for a user who
	// may not sign in any more.
	principal *Principal
	refused   bool
	known     map[string]model.ReadLocation
	settings  json.RawMessage
}

func (o *PluginObjects) runOwner(ctx context.Context, plugin PluginStatus, ownerID string) (*objectOwner, error) {
	owner := &objectOwner{}

	if ownerID != "" {
		if o.Principals == nil {
			owner.refused = true

			return owner, nil
		}

		principal, err := o.Principals(ctx, ownerID)

		var denied *AccessDeniedError
		if errors.As(err, &denied) || errors.Is(err, ErrUnauthenticated) {
			owner.refused = true

			return owner, nil
		}
		if err != nil {
			// Not knowing is not a refusal: the plugin would forget the
			// objects.
			return nil, errors.WithStack(err)
		}

		owner.principal = principal
		if owner.settings, err = effectiveSettings(principal, plugin); err != nil {
			return nil, err
		}
	}

	var err error
	owner.known, err = o.locations(ctx, ownerID)

	return owner, err
}

// active returns the objects a job of a plugin gets, enabled and valid, with
// the locations they name. The ones of a user who lost the right are left out:
// the plugin forgets them.
func (o *PluginObjects) active(ctx context.Context, plugin PluginStatus) ([]PluginRunObject, []model.ReadLocation, error) {
	objects, err := o.Store.ListPluginObjects(ctx, plugin.ID)
	if err != nil {
		return nil, nil, errors.WithStack(err)
	}

	states, err := o.Store.PluginObjectStates(ctx, plugin.ID)
	if err != nil {
		return nil, nil, errors.WithStack(err)
	}

	types := map[string]settings.ObjectType{}
	for _, t := range plugin.Objects {
		types[t.ID] = t
	}

	var active []PluginRunObject
	owners := map[string]*objectOwner{}
	used := map[string]model.ReadLocation{}

	for _, object := range objects {
		t, ok := types[object.Type]
		if !ok || !object.Enabled {
			continue
		}

		owner := owners[object.OwnerID]
		if owner == nil {
			if owner, err = o.runOwner(ctx, plugin, object.OwnerID); err != nil {
				return nil, nil, err
			}
			owners[object.OwnerID] = owner
		}

		run := PluginRunObject{ID: object.ID, Type: object.Type, Name: object.Name, Confirmed: states[object.ID].Confirmed}
		if object.OwnerID != "" {
			kind := PluginObjectKind{PluginID: plugin.ID, ObjectType: t}
			if owner.refused || kind.RequirePersonal(owner.principal) != nil {
				continue
			}
			run.Personal, run.Group, run.Settings = true, personalGroup(plugin.ID, object.OwnerID), owner.settings
		}

		values, locations, err := check(t, json.RawMessage(object.Values), owner.known)
		if err != nil {
			continue
		}
		for _, id := range locations {
			used[id] = owner.known[id]
		}

		run.Values = values
		active = append(active, run)
	}

	locations := slices.SortedFunc(maps.Values(used), func(a, b model.ReadLocation) int { return strings.Compare(a.ID, b.ID) })

	return active, locations, nil
}
