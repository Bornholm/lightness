package gorm

import (
	"context"

	"github.com/pkg/errors"
	"gorm.io/gorm"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
)

func (s *Store) SaveShellModule(ctx context.Context, module *model.ShellModule, code, base []byte, max int) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var existing model.ShellModule

		switch err := tx.First(&existing, "name = ?", module.Name).Error; {
		case err == nil:
			// Read here, in the transaction, so that a module disabled
			// while its new code arrives stays disabled.
			module.CreatedAt, module.Enabled = existing.CreatedAt, existing.Enabled
		case errors.Is(err, gorm.ErrRecordNotFound):
			var count int64
			if err := tx.Model(&model.ShellModule{}).Count(&count).Error; err != nil {
				return err
			}

			// Two additions at once may both pass: the cap keeps the
			// catalogue short, it does not have to be exact.
			if count >= int64(max) {
				return port.ErrConflict
			}
		default:
			return err
		}

		if err := tx.Save(module).Error; err != nil {
			return err
		}

		return tx.Save(&model.ShellModuleCode{Name: module.Name, Data: code, Base: base}).Error
	})

	return translate(err)
}

func (s *Store) ListShellModules(ctx context.Context) ([]model.ShellModule, error) {
	var modules []model.ShellModule
	if err := s.db.WithContext(ctx).Order("name").Find(&modules).Error; err != nil {
		return nil, translate(err)
	}

	return modules, nil
}

func (s *Store) GetShellModule(ctx context.Context, name string) (*model.ShellModule, error) {
	var module model.ShellModule
	if err := s.db.WithContext(ctx).First(&module, "name = ?", name).Error; err != nil {
		return nil, translate(err)
	}

	return &module, nil
}

func (s *Store) GetShellModuleCode(ctx context.Context, sha256 string) (*model.ShellModule, []byte, error) {
	var module model.ShellModule
	// The same code may be installed under two names: an enabled one is
	// enough to serve it. So is an archive of a base.
	if err := s.db.WithContext(ctx).Where("(sha256 = ? OR base_sha256 = ?) AND enabled = ?", sha256, sha256, true).Order("name").First(&module).Error; err != nil {
		return nil, nil, translate(err)
	}

	var code model.ShellModuleCode
	if err := s.db.WithContext(ctx).First(&code, "name = ?", module.Name).Error; err != nil {
		return nil, nil, translate(err)
	}

	if module.SHA256 != sha256 {
		return &module, code.Base, nil
	}

	return &module, code.Data, nil
}

func (s *Store) ShellModuleCode(ctx context.Context, name string) ([]byte, error) {
	var code model.ShellModuleCode
	if err := s.db.WithContext(ctx).First(&code, "name = ?", name).Error; err != nil {
		return nil, translate(err)
	}

	return code.Data, nil
}

func (s *Store) ShellModuleBase(ctx context.Context, name string) ([]byte, error) {
	var code model.ShellModuleCode
	if err := s.db.WithContext(ctx).Select("name", "base").First(&code, "name = ?", name).Error; err != nil {
		return nil, translate(err)
	}

	return code.Base, nil
}

func (s *Store) SetShellModuleEnabled(ctx context.Context, name string, enabled bool) error {
	result := s.db.WithContext(ctx).Model(&model.ShellModule{}).Where("name = ?", name).Update("enabled", enabled)
	if result.Error != nil {
		return translate(result.Error)
	}

	if result.RowsAffected == 0 {
		return translate(gorm.ErrRecordNotFound)
	}

	return nil
}

func (s *Store) DeleteShellModule(ctx context.Context, name string) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("name = ?", name).Delete(&model.ShellModuleCode{}).Error; err != nil {
			return err
		}

		result := tx.Where("name = ?", name).Delete(&model.ShellModule{})
		if result.Error != nil {
			return result.Error
		}

		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}

		return nil
	})

	return translate(err)
}
