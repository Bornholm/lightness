package service

import (
	"context"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

// PersonalReads lets users keep read-only locations of their own, for the
// objects they make for the plugins. As with PersonalStorages, a location
// belongs to the user who created it, and nobody else sees it.
type PersonalReads struct {
	Store port.ReadLocationStore
	// Storages gives a connection to start from, and what both kinds of
	// location share.
	Storages *PersonalStorages
	Readers  port.ReaderFactory
	Objects  *PluginObjects
	// Kinds are the connectors a user may pick, with the labels of a
	// read-only location.
	Kinds []StorageKind
	// Drive links the Google accounts the kinds with Account need.
	Drive *GoogleDrive
}

// PersonalReadInput is what a user submits to create or change a location.
type PersonalReadInput struct {
	// ID is empty for a new location, and Kind is read for a new one only.
	ID   string
	Kind string
	// From names a storage location of the user whose secrets a new location
	// takes when the form leaves them empty.
	From    string
	Name    string
	Enabled bool
	Values  map[string]string
	Secrets map[string]string
}

// Offered tells whether a plugin lets users make objects of their own: without
// one, these locations are of no use.
func (p *PersonalReads) Offered() bool { return p != nil && len(p.Objects.PersonalKinds()) > 0 }

// Require refuses a user no policy lets make an object of their own, and an
// instance without a key.
func (p *PersonalReads) Require(ctx context.Context, principal *Principal) error {
	if err := p.Storages.Available(ctx); err != nil {
		return err
	}

	err := errors.WithStack(port.ErrNotFound)
	for _, kind := range p.Objects.PersonalKinds() {
		if err = kind.RequirePersonal(principal); err == nil {
			return nil
		}
	}

	return err
}

// Kind returns a kind a user may pick.
func (p *PersonalReads) Kind(name string) (StorageKind, bool) {
	for _, kind := range p.Kinds {
		if kind.Name == name {
			return kind, true
		}
	}

	return StorageKind{}, false
}

// List returns the locations of the principal. It does not need the right: a
// user who lost it still sees and deletes what they own.
func (p *PersonalReads) List(ctx context.Context, principal *Principal) ([]model.ReadLocation, error) {
	locations, err := p.Store.ListReadLocations(ctx, principal.User.ID)

	return locations, errors.WithStack(err)
}

// Get returns a location of the principal. One of somebody else, one of the
// instance and one that does not exist give the same ErrNotFound.
func (p *PersonalReads) Get(ctx context.Context, principal *Principal, id string) (*model.ReadLocation, error) {
	location, err := p.Store.GetReadLocation(ctx, id)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	if !location.Personal() || location.OwnerID != principal.User.ID {
		return nil, errors.WithStack(port.ErrNotFound)
	}

	return location, nil
}

// Save creates or changes a location of the principal.
func (p *PersonalReads) Save(ctx context.Context, principal *Principal, input PersonalReadInput) (*model.ReadLocation, error) {
	if err := p.Require(ctx, principal); err != nil {
		return nil, err
	}

	now := time.Now()
	location := &model.ReadLocation{OwnerID: principal.User.ID, Kind: input.Kind, CreatedAt: now}

	switch {
	case input.ID != "":
		existing, err := p.Get(ctx, principal, input.ID)
		if err != nil {
			return nil, err
		}
		location = existing
	case input.From != "":
		source, err := p.Storages.Get(ctx, principal, input.From)
		if err != nil {
			return nil, err
		}
		location.Kind, location.SealedSecrets = source.Kind, source.SealedSecrets
	}

	kind, ok := p.Kind(location.Kind)
	if !ok {
		return nil, errors.WithStack(&StorageInputError{Message: "Type d'emplacement inconnu."})
	}

	if kind.Account && location.ID == "" {
		linked, err := p.Drive.Linked(ctx, principal.User.ID)
		if err != nil {
			return nil, err
		}
		if !linked {
			return nil, errors.WithStack(&StorageInputError{Message: "Reliez d'abord votre compte Google."})
		}
	}

	name, config, sealed, err := personalFields(ctx, p.Storages.Sealer, kind, input.Name, input.Values, input.Secrets, location.SealedSecrets)
	if err != nil {
		return nil, err
	}

	location.Name, location.Config, location.SealedSecrets = name, config, sealed
	location.Enabled, location.UpdatedAt = input.Enabled, now

	// This checks the settings without reaching the service.
	if _, err := p.Readers.OpenReader(ctx, location); err != nil {
		if errors.Is(err, port.ErrInvalid) && kind.Account {
			return nil, errors.WithStack(&StorageInputError{Message: "Ce lien ne désigne pas un dossier de Google Drive. Ouvrez le dossier dans Drive et copiez son adresse."})
		}
		if errors.Is(err, port.ErrInvalid) {
			return nil, errors.WithStack(&StorageInputError{Message: "Configuration refusée. Vérifiez l'adresse du service."})
		}

		return nil, errors.WithStack(err)
	}

	if location.ID == "" {
		err = p.Store.CreateUserReadLocation(ctx, location, model.MaxPersonalReadLocations)
	} else {
		err = p.Store.SaveReadLocation(ctx, location)
	}

	return location, errors.WithStack(err)
}

// Delete removes a location of the principal, never its content. It returns
// ErrConflict while an object names it.
func (p *PersonalReads) Delete(ctx context.Context, principal *Principal, id string) (*model.ReadLocation, error) {
	location, err := p.Get(ctx, principal, id)
	if err != nil {
		return nil, err
	}

	using, err := p.Objects.UsingLocation(ctx, location.ID)
	if err != nil {
		return nil, err
	}
	if len(using) > 0 {
		return location, errors.WithStack(port.ErrConflict)
	}

	return location, errors.WithStack(p.Store.DeleteReadLocation(ctx, location.ID))
}

// Diagnose lists a location of the principal and reads the start of a file.
func (p *PersonalReads) Diagnose(ctx context.Context, principal *Principal, id string) (*model.ReadLocation, ReadCheck, error) {
	if err := p.Require(ctx, principal); err != nil {
		return nil, ReadCheck{}, err
	}

	location, err := p.Get(ctx, principal, id)
	if err != nil {
		return nil, ReadCheck{}, err
	}

	reader, err := p.Readers.OpenReader(ctx, location)
	if err != nil {
		return location, ReadCheck{}, errors.WithStack(err)
	}
	check, err := CheckReader(ctx, reader)

	return location, check, err
}
