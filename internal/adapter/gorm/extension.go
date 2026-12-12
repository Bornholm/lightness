package gorm

import (
	"context"

	"gorm.io/gorm"

	"github.com/bornholm/lightness/internal/core/model"
)

func (s *Store) SaveExtension(ctx context.Context, extension *model.Extension, files []model.ExtensionFile) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("extension_id = ?", extension.ID).Delete(&model.ExtensionFile{}).Error; err != nil {
			return err
		}

		if err := tx.Save(extension).Error; err != nil {
			return err
		}

		for i := range files {
			files[i].ExtensionID = extension.ID

			if err := tx.Create(&files[i]).Error; err != nil {
				return err
			}
		}

		return nil
	})

	return translate(err)
}

func (s *Store) GetExtension(ctx context.Context, id string) (*model.Extension, error) {
	var extension model.Extension
	if err := s.db.WithContext(ctx).First(&extension, "id = ?", id).Error; err != nil {
		return nil, translate(err)
	}

	return &extension, nil
}

func (s *Store) ListExtensions(ctx context.Context) ([]model.Extension, error) {
	var extensions []model.Extension
	if err := s.db.WithContext(ctx).Order("priority DESC, id").Find(&extensions).Error; err != nil {
		return nil, translate(err)
	}

	return extensions, nil
}

func (s *Store) UpdateExtension(ctx context.Context, extension *model.Extension) error {
	result := s.db.WithContext(ctx).Model(&model.Extension{}).Where("id = ?", extension.ID).
		Select("Status", "Approved", "Priority", "ApprovedAt").Updates(extension)
	if result.Error != nil {
		return translate(result.Error)
	}

	if result.RowsAffected == 0 {
		return translate(gorm.ErrRecordNotFound)
	}

	return nil
}

func (s *Store) DeleteExtension(ctx context.Context, id string) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("extension_id = ?", id).Delete(&model.ExtensionFile{}).Error; err != nil {
			return err
		}

		return tx.Where("id = ?", id).Delete(&model.Extension{}).Error
	})

	return translate(err)
}

func (s *Store) GetExtensionFile(ctx context.Context, id, path string) (*model.ExtensionFile, error) {
	var file model.ExtensionFile
	if err := s.db.WithContext(ctx).First(&file, "extension_id = ? AND path = ?", id, path).Error; err != nil {
		return nil, translate(err)
	}

	return &file, nil
}
