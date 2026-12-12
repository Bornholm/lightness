package gorm

import (
	"context"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/google/uuid"
	"github.com/pkg/errors"
	"gorm.io/gorm"
)

func (s *Store) UpsertUser(ctx context.Context, identity model.Identity, now time.Time) (*model.User, error) {
	var user model.User

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		err := tx.Where("issuer = ? AND subject = ?", identity.Issuer, identity.Subject).First(&user).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			user = model.User{
				ID:          uuid.NewString(),
				Issuer:      identity.Issuer,
				Subject:     identity.Subject,
				Email:       identity.Email,
				DisplayName: identity.DisplayName,
				CreatedAt:   now,
				LastLoginAt: now,
			}

			return tx.Create(&user).Error
		}
		if err != nil {
			return err
		}

		user.Email = identity.Email
		user.DisplayName = identity.DisplayName
		user.LastLoginAt = now

		return tx.Save(&user).Error
	})
	if err != nil {
		return nil, translate(err)
	}

	return &user, nil
}

func (s *Store) GetUser(ctx context.Context, id string) (*model.User, error) {
	var user model.User
	if err := s.db.WithContext(ctx).First(&user, "id = ?", id).Error; err != nil {
		return nil, translate(err)
	}

	return &user, nil
}

func (s *Store) CreateSession(ctx context.Context, session *model.Session) error {
	return translate(s.db.WithContext(ctx).Create(session).Error)
}

func (s *Store) GetSession(ctx context.Context, tokenHash string) (*model.Session, error) {
	var session model.Session
	if err := s.db.WithContext(ctx).First(&session, "token_hash = ?", tokenHash).Error; err != nil {
		return nil, translate(err)
	}

	return &session, nil
}

func (s *Store) DeleteSession(ctx context.Context, tokenHash string) error {
	return translate(s.db.WithContext(ctx).Delete(&model.Session{}, "token_hash = ?", tokenHash).Error)
}

func (s *Store) DeleteExpiredSessions(ctx context.Context, now time.Time) error {
	return translate(s.db.WithContext(ctx).Delete(&model.Session{}, "expires_at < ?", now).Error)
}

func (s *Store) AppendAudit(ctx context.Context, entry *model.AuditEntry) error {
	if entry.ID == "" {
		entry.ID = uuid.NewString()
	}

	return translate(s.db.WithContext(ctx).Create(entry).Error)
}

func (s *Store) ListAudit(ctx context.Context, limit int) ([]model.AuditEntry, error) {
	var entries []model.AuditEntry
	if err := s.db.WithContext(ctx).Order("started_at DESC").Limit(limit).Find(&entries).Error; err != nil {
		return nil, translate(err)
	}

	return entries, nil
}
