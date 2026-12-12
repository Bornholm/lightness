package gorm

import (
	"context"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

func (s *Store) ListProviders(ctx context.Context) ([]model.LLMProvider, error) {
	var providers []model.LLMProvider
	if err := s.db.WithContext(ctx).Order("name").Find(&providers).Error; err != nil {
		return nil, translate(err)
	}

	return providers, nil
}

func (s *Store) GetProvider(ctx context.Context, id string) (*model.LLMProvider, error) {
	var provider model.LLMProvider
	if err := s.db.WithContext(ctx).First(&provider, "id = ?", id).Error; err != nil {
		return nil, translate(err)
	}

	return &provider, nil
}

func (s *Store) SaveProvider(ctx context.Context, provider *model.LLMProvider) error {
	if provider.ID == "" {
		provider.ID = uuid.NewString()
	}

	return translate(s.db.WithContext(ctx).Save(provider).Error)
}

// DeleteProvider removes a provider with its models and the tokens users
// hold for it.
func (s *Store) DeleteProvider(ctx context.Context, id string) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Delete(&model.LLMModel{}, "provider_id = ?", id).Error; err != nil {
			return err
		}
		if err := tx.Delete(&model.UserProviderToken{}, "provider_id = ?", id).Error; err != nil {
			return err
		}

		return tx.Delete(&model.LLMProvider{}, "id = ?", id).Error
	})

	return translate(err)
}

func (s *Store) ListModels(ctx context.Context) ([]model.LLMModel, error) {
	var models []model.LLMModel
	if err := s.db.WithContext(ctx).Order("label, name").Find(&models).Error; err != nil {
		return nil, translate(err)
	}

	return models, nil
}

func (s *Store) GetModel(ctx context.Context, id string) (*model.LLMModel, error) {
	var m model.LLMModel
	if err := s.db.WithContext(ctx).First(&m, "id = ?", id).Error; err != nil {
		return nil, translate(err)
	}

	return &m, nil
}

func (s *Store) SaveModel(ctx context.Context, m *model.LLMModel) error {
	if m.ID == "" {
		m.ID = uuid.NewString()
	}

	return translate(s.db.WithContext(ctx).Save(m).Error)
}

func (s *Store) DeleteModel(ctx context.Context, id string) error {
	return translate(s.db.WithContext(ctx).Delete(&model.LLMModel{}, "id = ?", id).Error)
}

func (s *Store) GetUserToken(ctx context.Context, userID, providerID string) (*model.UserProviderToken, error) {
	var token model.UserProviderToken
	err := s.db.WithContext(ctx).First(&token, "user_id = ? AND provider_id = ?", userID, providerID).Error
	if err != nil {
		return nil, translate(err)
	}

	return &token, nil
}

func (s *Store) SaveUserToken(ctx context.Context, token *model.UserProviderToken) error {
	return translate(s.db.WithContext(ctx).Save(token).Error)
}

func (s *Store) DeleteUserToken(ctx context.Context, userID, providerID string) error {
	err := s.db.WithContext(ctx).Delete(&model.UserProviderToken{}, "user_id = ? AND provider_id = ?", userID, providerID).Error

	return translate(err)
}

func (s *Store) ListUserTokenProviders(ctx context.Context, userID string) ([]string, error) {
	var ids []string
	err := s.db.WithContext(ctx).Model(&model.UserProviderToken{}).Where("user_id = ?", userID).Pluck("provider_id", &ids).Error
	if err != nil {
		return nil, translate(err)
	}

	return ids, nil
}
