package gorm

import (
	"context"
	"strings"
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

// auditQuery applies the filters of a query, its limit and cursor aside.
func auditQuery(tx *gorm.DB, query model.AuditQuery) *gorm.DB {
	if !query.Since.IsZero() {
		tx = tx.Where("started_at >= ?", query.Since)
	}

	if !query.Until.IsZero() {
		tx = tx.Where("started_at < ?", query.Until)
	}

	if query.Action != "" {
		tx = tx.Where("action = ?", query.Action)
	}

	if query.CorrelationID != "" {
		tx = tx.Where("correlation_id = ?", query.CorrelationID)
	}

	if text := strings.TrimSpace(query.Text); text != "" {
		like := "%" + escapeLike(strings.ToLower(text)) + "%"
		cond := tx.Session(&gorm.Session{NewDB: true}).
			Where("LOWER(actor) LIKE ? ESCAPE '\\'", like).
			Or("LOWER(target) LIKE ? ESCAPE '\\'", like).
			Or("LOWER(action) LIKE ? ESCAPE '\\'", like).
			Or("LOWER(correlation_id) LIKE ? ESCAPE '\\'", like)
		if len(query.Actors) > 0 {
			cond = cond.Or("actor IN ?", query.Actors)
		}
		tx = tx.Where(cond)
	}

	// The groups follow AuditEntry.Category: a refusal first, then a
	// failure, then a change of configuration, each entry in one group.
	switch query.Category {
	case model.AuditDenied:
		tx = tx.Where(deniedSQL, model.AuditDeniedDecisions, model.AuditDeniedStatuses)
	case model.AuditFailed:
		tx = tx.Where("status IN ?", model.AuditFailedStatuses).Not(deniedSQL, model.AuditDeniedDecisions, model.AuditDeniedStatuses)
	case model.AuditAdmin:
		cond := tx.Session(&gorm.Session{NewDB: true})
		for i, prefix := range model.AuditAdminPrefixes {
			if i == 0 {
				cond = cond.Where("action LIKE ? ESCAPE '\\'", escapeLike(prefix)+"%")
			} else {
				cond = cond.Or("action LIKE ? ESCAPE '\\'", escapeLike(prefix)+"%")
			}
		}
		tx = tx.Where(cond).
			Not(deniedSQL, model.AuditDeniedDecisions, model.AuditDeniedStatuses).
			Not("status IN ?", model.AuditFailedStatuses)
	}

	return tx
}

// deniedSQL selects the refusals.
const deniedSQL = "(decision IN ? OR status IN ?)"

// escapeLike makes a text literal inside a LIKE pattern.
func escapeLike(value string) string {
	return strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(value)
}

func (s *Store) QueryAudit(ctx context.Context, query model.AuditQuery) ([]model.AuditEntry, error) {
	tx := auditQuery(s.db.WithContext(ctx).Model(&model.AuditEntry{}), query)

	// The cursor orders on the start, then the identifier, which entries of
	// the same instant share no more.
	if b := query.Before; b != nil {
		tx = tx.Where("(started_at < ? OR (started_at = ? AND id < ?))", b.StartedAt, b.StartedAt, b.ID)
	}

	if query.Limit > 0 {
		tx = tx.Limit(query.Limit)
	}

	var entries []model.AuditEntry
	if err := tx.Order("started_at DESC").Order("id DESC").Find(&entries).Error; err != nil {
		return nil, translate(err)
	}

	return entries, nil
}

func (s *Store) CountAudit(ctx context.Context, query model.AuditQuery) (int64, error) {
	var count int64
	if err := auditQuery(s.db.WithContext(ctx).Model(&model.AuditEntry{}), query).Count(&count).Error; err != nil {
		return 0, translate(err)
	}

	return count, nil
}

func (s *Store) AuditActions(ctx context.Context) ([]string, error) {
	var actions []string
	if err := s.db.WithContext(ctx).Model(&model.AuditEntry{}).Distinct("action").Order("action").Pluck("action", &actions).Error; err != nil {
		return nil, translate(err)
	}

	return actions, nil
}

func (s *Store) GetAudit(ctx context.Context, id string) (*model.AuditEntry, error) {
	var entry model.AuditEntry
	if err := s.db.WithContext(ctx).First(&entry, "id = ?", id).Error; err != nil {
		return nil, translate(err)
	}

	return &entry, nil
}
