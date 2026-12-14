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
				LastSeenAt:  now,
			}

			return tx.Create(&user).Error
		}
		if err != nil {
			return err
		}

		// A refused sign-in leaves no trace on the account.
		if user.Blocked() {
			return nil
		}

		user.Email = identity.Email
		user.DisplayName = identity.DisplayName
		user.LastLoginAt = now
		user.LastSeenAt = now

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

func (s *Store) ListUsers(ctx context.Context) ([]model.User, error) {
	var users []model.User
	if err := s.db.WithContext(ctx).Order("last_login_at DESC").Order("id").Find(&users).Error; err != nil {
		return nil, translate(err)
	}

	return users, nil
}

func (s *Store) UserUsage(ctx context.Context) (map[string]model.UserUsage, error) {
	// The sums are made here: the databases do not agree on the type of
	// an aggregated date.
	var workspaces []model.Workspace

	err := s.db.WithContext(ctx).Select("owner_id", "status", "used_bytes", "updated_at").Find(&workspaces).Error
	if err != nil {
		return nil, translate(err)
	}

	usage := make(map[string]model.UserUsage)

	for _, w := range workspaces {
		u := usage[w.OwnerID]
		u.Created++

		if w.Status == model.WorkspaceActive {
			u.Active++
			u.UsedBytes += w.UsedBytes
		}

		if w.UpdatedAt.After(u.LastActivity) {
			u.LastActivity = w.UpdatedAt
		}

		usage[w.OwnerID] = u
	}

	return usage, nil
}

func (s *Store) TouchUser(ctx context.Context, id string, now time.Time) error {
	return translate(s.db.WithContext(ctx).Model(&model.User{}).Where("id = ?", id).UpdateColumn("last_seen_at", now).Error)
}

func (s *Store) SetUserBlocked(ctx context.Context, id string, at *time.Time, by string) (*model.User, error) {
	var user model.User

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.First(&user, "id = ?", id).Error; err != nil {
			return err
		}

		user.BlockedAt, user.BlockedBy = at, by
		if at == nil {
			user.BlockedBy = ""
		}

		if err := tx.Model(&user).Select("blocked_at", "blocked_by").Updates(&user).Error; err != nil {
			return err
		}

		if at == nil {
			return nil
		}

		return tx.Delete(&model.Session{}, "user_id = ?", id).Error
	})
	if err != nil {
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
