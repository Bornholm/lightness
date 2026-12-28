package gorm

import (
	"context"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"gorm.io/gorm"
)

// deleteShares removes the shares a query selects, and their copies.
func deleteShares(tx *gorm.DB, query string, args ...any) error {
	var ids []string
	if err := tx.Model(&model.Share{}).Where(query, args...).Pluck("id", &ids).Error; err != nil || len(ids) == 0 {
		return err
	}
	if err := tx.Delete(&model.ShareContent{}, "share_id IN ?", ids).Error; err != nil {
		return err
	}

	return tx.Delete(&model.Share{}, "id IN ?", ids).Error
}

func (s *Store) CreateShare(ctx context.Context, share *model.Share, data []byte, maxCount int, maxBytes int64) error {
	return translate(s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Two requests of one person wait for each other here, so that neither
		// counts without the other. The write changes nothing.
		if err := tx.Model(&model.User{}).Where("id = ?", share.OwnerID).UpdateColumn("id", share.OwnerID).Error; err != nil {
			return err
		}
		if err := deleteShares(tx, "expires_at <= ?", share.CreatedAt); err != nil {
			return err
		}

		var held struct {
			Count int
			Bytes int64
		}
		err := tx.Model(&model.Share{}).Where("owner_id = ?", share.OwnerID).
			Select("COUNT(*) AS count, COALESCE(SUM(size), 0) AS bytes").Scan(&held).Error
		if err != nil {
			return err
		}
		if held.Count >= maxCount || held.Bytes+share.Size > maxBytes {
			return port.ErrConflict
		}

		if err := tx.Create(share).Error; err != nil {
			return err
		}

		return tx.Create(&model.ShareContent{ShareID: share.ID, Data: data}).Error
	}))
}

func (s *Store) ShareByToken(ctx context.Context, token string, now time.Time) (*model.Share, error) {
	var share model.Share
	if err := s.db.WithContext(ctx).First(&share, "token = ? AND expires_at > ?", token, now).Error; err != nil {
		return nil, translate(err)
	}

	return &share, nil
}

func (s *Store) ShareContent(ctx context.Context, id string) ([]byte, error) {
	var content model.ShareContent
	if err := s.db.WithContext(ctx).First(&content, "share_id = ?", id).Error; err != nil {
		return nil, translate(err)
	}

	return content.Data, nil
}

func (s *Store) ListShares(ctx context.Context, ownerID string, now time.Time) ([]model.Share, error) {
	query := s.db.WithContext(ctx).Where("expires_at > ?", now).Order("created_at DESC, id")
	if ownerID != "" {
		query = query.Where("owner_id = ?", ownerID)
	}

	var shares []model.Share

	return shares, translate(query.Find(&shares).Error)
}

func (s *Store) DeleteShare(ctx context.Context, ownerID, id string) (*model.Share, error) {
	var share model.Share

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		query := tx.Where("id = ?", id)
		if ownerID != "" {
			query = query.Where("owner_id = ?", ownerID)
		}
		if err := query.First(&share).Error; err != nil {
			return err
		}

		return deleteShares(tx, "id = ?", id)
	})
	if err != nil {
		return nil, translate(err)
	}

	return &share, nil
}

func (s *Store) DeleteWorkspaceShares(ctx context.Context, workspaceID string) error {
	return translate(s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return deleteShares(tx, "workspace_id = ?", workspaceID)
	}))
}

var _ port.ShareStore = &Store{}
