package service

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

// StorageField is one setting of a connector kind a user may fill.
type StorageField struct {
	Key      string
	Label    string
	Secret   bool
	Required bool
}

// StorageKind is a connector kind a user may pick for a personal location.
type StorageKind struct {
	Name   string
	Fields []StorageField
	// Account is set for a kind that reads with the account the user linked.
	Account bool
}

// StorageInputError is a personal location the service refuses to save.
// Message is meant for its owner.
type StorageInputError struct {
	Message string
}

func (e *StorageInputError) Error() string { return "invalid storage location: " + e.Message }

// PersonalStorageInput is what a user submits to create or change one of
// their locations.
type PersonalStorageInput struct {
	// ID is empty for a new location.
	ID string
	// Kind is read for a new location only: the objects of a location would
	// not follow a change of connector.
	Kind    string
	Name    string
	Enabled bool
	// ReadableFiles puts the files of each new workspace under their real
	// names in its folder, synchronised both ways.
	ReadableFiles bool
	// Values holds the settings that are not secret.
	Values map[string]string
	// Secrets holds the secrets typed in the form. An empty value keeps
	// the one already sealed.
	Secrets map[string]string
}

// PersonalStorages lets users keep their own remote storage locations. A
// location belongs to the user who created it: nobody else sees it, picks it
// or changes it, and its secrets stay sealed with the instance key.
type PersonalStorages struct {
	Store      port.WorkspaceStore
	Connectors port.ConnectorFactory
	Sealer     port.SecretSealer
	// Kinds are the connectors a user may pick: remote services only.
	Kinds []StorageKind
	// Prepare checks a location that uses the account of its owner, and
	// completes its settings. Nil, there is none.
	Prepare func(ctx context.Context, location *model.StorageLocation) error
	Now     func() time.Time
}

func (p *PersonalStorages) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}

	return time.Now()
}

// Available returns port.ErrNoEncryptionKey, or the configuration error of
// the key, when personal locations cannot be used on this instance.
func (p *PersonalStorages) Available(ctx context.Context) error {
	if p.Sealer == nil {
		return errors.WithStack(port.ErrNoEncryptionKey)
	}

	return errors.WithStack(p.Sealer.Available(ctx))
}

// Allowed tells whether the principal's policies grant personal locations.
func (p *PersonalStorages) Allowed(principal *Principal) model.Decision {
	return principal.Policies.Evaluate(model.ResourceStorage, model.PersonalStorages, nil)
}

// Kind returns a kind a user may pick.
func (p *PersonalStorages) Kind(name string) (StorageKind, bool) {
	for _, kind := range p.Kinds {
		if kind.Name == name {
			return kind, true
		}
	}

	return StorageKind{}, false
}

// List returns the locations of the principal. It does not need the right:
// a user who lost it still sees, disables and deletes what they own.
func (p *PersonalStorages) List(ctx context.Context, principal *Principal) ([]model.StorageLocation, error) {
	locations, err := p.Store.ListUserStorages(ctx, principal.User.ID)

	return locations, errors.WithStack(err)
}

// Get returns a location of the principal. A location of somebody else and
// a location that does not exist give the same ErrNotFound.
func (p *PersonalStorages) Get(ctx context.Context, principal *Principal, id string) (*model.StorageLocation, error) {
	location, err := p.Store.GetStorage(ctx, id)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	if !location.Personal() || location.OwnerID != principal.User.ID {
		return nil, errors.WithStack(port.ErrNotFound)
	}

	return location, nil
}

// Require refuses a user who may not have a location of their own, and an
// instance without a key.
func (p *PersonalStorages) Require(ctx context.Context, principal *Principal) error {
	return p.require(ctx, principal)
}

// require refuses what needs the right to personal locations and the key.
func (p *PersonalStorages) require(ctx context.Context, principal *Principal) error {
	if err := p.Available(ctx); err != nil {
		return err
	}

	return errors.WithStack(principal.Require(model.ResourceStorage, model.PersonalStorages))
}

const (
	maxValueLength  = 1024
	maxSecretLength = 4096
)

// personalFields reads what a user typed for a personal location: its name,
// its settings, and its secrets, sealed. An empty secret keeps the one of
// kept. Nothing the user typed as a secret goes into an error.
func personalFields(ctx context.Context, sealer port.SecretSealer, kind StorageKind, name string, values, secrets map[string]string, kept map[string][]byte) (string, map[string]string, map[string][]byte, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 120 {
		return "", nil, nil, errors.WithStack(&StorageInputError{Message: "Donnez un nom de 120 caractères au plus."})
	}

	config := map[string]string{}
	sealed := map[string][]byte{}

	for _, field := range kind.Fields {
		if !field.Secret {
			value := strings.TrimSpace(values[field.Key])

			switch {
			case value == "" && field.Required:
				return "", nil, nil, errors.WithStack(&StorageInputError{Message: "Champ obligatoire manquant : " + field.Label + "."})
			case len(value) > maxValueLength:
				return "", nil, nil, errors.WithStack(&StorageInputError{Message: "Valeur trop longue : " + field.Label + "."})
			case value != "":
				config[field.Key] = value
			}

			continue
		}

		typed := secrets[field.Key]

		switch {
		case len(typed) > maxSecretLength:
			return "", nil, nil, errors.WithStack(&StorageInputError{Message: "Valeur trop longue : " + field.Label + "."})
		case typed != "":
			value, err := sealer.Seal(ctx, typed)
			if err != nil {
				return "", nil, nil, errors.WithStack(err)
			}

			sealed[field.Key] = value
		case len(kept[field.Key]) > 0:
			sealed[field.Key] = kept[field.Key]
		case field.Required:
			return "", nil, nil, errors.WithStack(&StorageInputError{Message: "Champ obligatoire manquant : " + field.Label + "."})
		}
	}

	return name, config, sealed, nil
}

// badDriveFolder answers a link lightness finds no folder with.
const badDriveFolder = "Ce lien ne désigne pas un dossier de votre Google Drive. Ouvrez le dossier dans Drive et copiez son adresse."

// Save creates or changes a location of the principal. Secrets are sealed
// before they reach the store, and an empty secret keeps the sealed one.
// Nothing the user typed as a secret goes into an error.
func (p *PersonalStorages) Save(ctx context.Context, principal *Principal, input PersonalStorageInput) (*model.StorageLocation, error) {
	if err := p.require(ctx, principal); err != nil {
		return nil, err
	}

	now := p.now()
	location := &model.StorageLocation{OwnerID: principal.User.ID, Kind: input.Kind, CreatedAt: now}

	if input.ID != "" {
		existing, err := p.Get(ctx, principal, input.ID)
		if err != nil {
			return nil, err
		}

		location = existing
	}

	kind, ok := p.Kind(location.Kind)
	if !ok {
		return nil, errors.WithStack(&StorageInputError{Message: "Type d'emplacement inconnu."})
	}

	name, config, sealed, err := personalFields(ctx, p.Sealer, kind, input.Name, input.Values, input.Secrets, location.SealedSecrets)
	if err != nil {
		return nil, err
	}

	candidate := *location
	candidate.Name = name
	candidate.Enabled = input.Enabled
	candidate.ReadableFiles = input.ReadableFiles
	candidate.Config = config
	candidate.SealedSecrets = sealed
	candidate.UpdatedAt = now

	if kind.Account && p.Prepare != nil {
		if location.ID == "" {
			// Prepare may make a folder: not for a location refused later. The
			// store has the last word, on two of them created at once.
			owned, err := p.Store.ListUserStorages(ctx, principal.User.ID)
			if err != nil {
				return nil, errors.WithStack(err)
			}
			if len(owned) >= model.MaxPersonalStorages {
				return nil, errors.WithStack(port.ErrLimitReached)
			}
		}

		// The workspaces are in the folder the location has: an empty field
		// does not send them to another.
		for key, value := range location.Config {
			if config[key] == "" {
				config[key] = value
			}
		}

		if err := p.Prepare(ctx, &candidate); errors.Is(err, port.ErrInvalid) || errors.Is(err, port.ErrNotFound) {
			return nil, errors.WithStack(&StorageInputError{Message: badDriveFolder})
		} else if err != nil {
			return nil, err
		}
	}

	// Opening a connector checks its settings without reaching the
	// service.
	if _, err := p.Connectors.Open(ctx, &candidate); err != nil {
		if errors.Is(err, port.ErrInvalid) {
			return nil, errors.WithStack(&StorageInputError{Message: "Configuration refusée. Vérifiez l'adresse du service."})
		}

		return nil, errors.WithStack(err)
	}

	if candidate.ID == "" {
		err = p.Store.CreateUserStorage(ctx, &candidate, model.MaxPersonalStorages)
	} else {
		err = p.Store.SaveStorage(ctx, &candidate)
	}
	if err != nil {
		return nil, errors.WithStack(err)
	}

	return &candidate, nil
}

// SetEnabled enables or disables a location of the principal. Disabling
// closes the workspaces on it until it is enabled again.
func (p *PersonalStorages) SetEnabled(ctx context.Context, principal *Principal, id string, enabled bool) (*model.StorageLocation, error) {
	location, err := p.Get(ctx, principal, id)
	if err != nil {
		return nil, err
	}

	location.Enabled = enabled
	location.UpdatedAt = p.now()

	return location, errors.WithStack(p.Store.SaveStorage(ctx, location))
}

// Delete removes a location of the principal, never its content. It returns
// ErrConflict while a workspace lives there.
func (p *PersonalStorages) Delete(ctx context.Context, principal *Principal, id string) (*model.StorageLocation, error) {
	location, err := p.Get(ctx, principal, id)
	if err != nil {
		return nil, err
	}

	return location, errors.WithStack(p.Store.DeleteStorage(ctx, location.ID))
}

// Diagnose exercises a location of the principal. The error names the step
// that failed and the host, never a secret.
func (p *PersonalStorages) Diagnose(ctx context.Context, principal *Principal, id string) (*model.StorageLocation, error) {
	if err := p.require(ctx, principal); err != nil {
		return nil, err
	}

	location, err := p.Get(ctx, principal, id)
	if err != nil {
		return nil, err
	}

	connector, err := p.Connectors.Open(ctx, location)
	if err != nil {
		return location, errors.WithStack(err)
	}

	return location, Diagnose(ctx, connector)
}
