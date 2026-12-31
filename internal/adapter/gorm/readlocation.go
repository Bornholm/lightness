package gorm

import (
	"context"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/google/uuid"
	"github.com/pkg/errors"
	"gorm.io/gorm"
)

var _ port.ReadLocationStore = (*Store)(nil)

func (s *Store) ListReadLocations(ctx context.Context, ownerID string) ([]model.ReadLocation, error) {
	var locations []model.ReadLocation
	if err := s.db.WithContext(ctx).Where("owner_id = ?", ownerID).Order("name").Order("id").Find(&locations).Error; err != nil {
		return nil, translate(err)
	}

	return locations, nil
}

func (s *Store) GetReadLocation(ctx context.Context, id string) (*model.ReadLocation, error) {
	var location model.ReadLocation
	if err := s.db.WithContext(ctx).First(&location, "id = ?", id).Error; err != nil {
		return nil, translate(err)
	}

	return &location, nil
}

// CreateUserReadLocation counts and inserts in one transaction, as
// CreateUserStorage does.
func (s *Store) CreateUserReadLocation(ctx context.Context, location *model.ReadLocation, limit int) error {
	if location.OwnerID == "" {
		return errors.Wrap(port.ErrInvalid, "a personal location has an owner")
	}
	if location.ID == "" {
		location.ID = uuid.NewString()
	}

	return translate(s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var count int64
		if err := tx.Model(&model.ReadLocation{}).Where("owner_id = ?", location.OwnerID).Count(&count).Error; err != nil {
			return err
		}
		if count >= int64(limit) {
			return port.ErrLimitReached
		}

		return tx.Create(location).Error
	}))
}

func (s *Store) SaveReadLocation(ctx context.Context, location *model.ReadLocation) error {
	if location.ID == "" {
		location.ID = uuid.NewString()
	}

	return translate(s.db.WithContext(ctx).Save(location).Error)
}

func (s *Store) DeleteReadLocation(ctx context.Context, id string) error {
	return translate(s.db.WithContext(ctx).Delete(&model.ReadLocation{}, "id = ?", id).Error)
}

func (s *Store) DeleteReadLocationsOfKind(ctx context.Context, ownerID, kind string) (int, error) {
	query := s.db.WithContext(ctx).Where("kind = ? AND owner_id <> ''", kind)
	if ownerID != "" {
		query = query.Where("owner_id = ?", ownerID)
	}

	result := query.Delete(&model.ReadLocation{})

	return int(result.RowsAffected), translate(result.Error)
}
