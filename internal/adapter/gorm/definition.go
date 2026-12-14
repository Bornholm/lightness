package gorm

import (
	"context"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"gorm.io/gorm/clause"
)

func (s *Store) ListDefinitions(ctx context.Context) ([]model.Definition, error) {
	var entries []model.Definition
	if err := s.db.WithContext(ctx).Order("kind").Order("key").Find(&entries).Error; err != nil {
		return nil, translate(err)
	}

	return entries, nil
}

func (s *Store) SaveDefinition(ctx context.Context, entry *model.Definition) error {
	return translate(s.db.WithContext(ctx).Clauses(clause.OnConflict{UpdateAll: true}).Create(entry).Error)
}

func (s *Store) DeleteDefinition(ctx context.Context, kind model.DefinitionKind, key string) error {
	return translate(s.db.WithContext(ctx).Delete(&model.Definition{}, "kind = ? AND key = ?", kind, key).Error)
}

func (s *Store) SetDefinitionEnabled(ctx context.Context, kind model.DefinitionKind, key string, enabled bool) error {
	result := s.db.WithContext(ctx).Model(&model.Definition{}).Where("kind = ? AND key = ?", kind, key).Update("enabled", enabled)
	if result.Error != nil {
		return translate(result.Error)
	}

	if result.RowsAffected == 0 {
		return port.ErrNotFound
	}

	return nil
}

func (s *Store) DefinitionsDisabled(ctx context.Context, kind model.DefinitionKind) (map[string]bool, error) {
	var keys []string

	err := s.db.WithContext(ctx).Model(&model.Definition{}).Where("kind = ? AND enabled = ?", kind, false).Pluck("key", &keys).Error
	if err != nil {
		return nil, translate(err)
	}

	disabled := make(map[string]bool, len(keys))
	for _, key := range keys {
		disabled[key] = true
	}

	return disabled, nil
}

func (s *Store) LastDefinitionSync(ctx context.Context) (*model.DefinitionSync, error) {
	var sync model.DefinitionSync
	if err := s.db.WithContext(ctx).First(&sync, "id = ?", 1).Error; err != nil {
		return nil, translate(err)
	}

	return &sync, nil
}

func (s *Store) SaveDefinitionSync(ctx context.Context, sync *model.DefinitionSync) error {
	sync.ID = 1

	return translate(s.db.WithContext(ctx).Clauses(clause.OnConflict{UpdateAll: true}).Create(sync).Error)
}

var _ port.DefinitionStore = &Store{}
