package gorm

import (
	"context"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/google/uuid"
)

var _ port.ReadLocationStore = (*Store)(nil)

func (s *Store) ListReadLocations(ctx context.Context) ([]model.ReadLocation, error) {
	var locations []model.ReadLocation
	if err := s.db.WithContext(ctx).Order("name").Order("id").Find(&locations).Error; err != nil {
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

func (s *Store) SaveReadLocation(ctx context.Context, location *model.ReadLocation) error {
	if location.ID == "" {
		location.ID = uuid.NewString()
	}

	return translate(s.db.WithContext(ctx).Save(location).Error)
}

func (s *Store) DeleteReadLocation(ctx context.Context, id string) error {
	return translate(s.db.WithContext(ctx).Delete(&model.ReadLocation{}, "id = ?", id).Error)
}
