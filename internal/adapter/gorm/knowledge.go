package gorm

import (
	"context"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/google/uuid"
	"github.com/pkg/errors"
	"gorm.io/gorm"
)

var _ port.KnowledgeStore = &Store{}

func (s *Store) ListKnowledgeBases(ctx context.Context, ownerID string) ([]model.KnowledgeBase, error) {
	var bases []model.KnowledgeBase

	err := s.db.WithContext(ctx).
		Where("owner_id = ? AND status = ?", ownerID, model.KnowledgeBaseActive).
		Order("name").Find(&bases).Error

	return bases, translate(err)
}

func (s *Store) ListAllKnowledgeBases(ctx context.Context) ([]model.KnowledgeBase, error) {
	var bases []model.KnowledgeBase

	err := s.db.WithContext(ctx).Where("status = ?", model.KnowledgeBaseActive).Order("id").Find(&bases).Error

	return bases, translate(err)
}

func (s *Store) GetKnowledgeBase(ctx context.Context, id string) (*model.KnowledgeBase, error) {
	var base model.KnowledgeBase
	if err := s.db.WithContext(ctx).First(&base, "id = ?", id).Error; err != nil {
		return nil, translate(err)
	}

	return &base, nil
}

func (s *Store) CreateKnowledgeBase(ctx context.Context, base *model.KnowledgeBase, limit int) error {
	if base.ID == "" {
		base.ID = uuid.NewString()
	}

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if base.Personal() {
			var count int64

			if err := tx.Model(&model.KnowledgeBase{}).
				Where("owner_id = ? AND status = ?", base.OwnerID, model.KnowledgeBaseActive).
				Count(&count).Error; err != nil {
				return err
			}
			if count >= int64(limit) {
				return port.ErrLimitReached
			}
		}

		return tx.Create(base).Error
	})

	return translate(err)
}

func (s *Store) SaveKnowledgeBase(ctx context.Context, base *model.KnowledgeBase) error {
	err := s.db.WithContext(ctx).Model(&model.KnowledgeBase{}).Where("id = ?", base.ID).
		Select("name", "description", "updated_at").
		Updates(map[string]any{"name": base.Name, "description": base.Description, "updated_at": base.UpdatedAt}).Error

	return translate(err)
}

func (s *Store) DeleteKnowledgeBase(ctx context.Context, id string, purge *model.KnowledgeTask, now time.Time) error {
	if purge.ID == "" {
		purge.ID = uuid.NewString()
	}

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		result := tx.Model(&model.KnowledgeBase{}).
			Where("id = ? AND status = ?", id, model.KnowledgeBaseActive).
			Updates(map[string]any{"status": model.KnowledgeBaseDeleted, "updated_at": now})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return port.ErrNotFound
		}

		for _, table := range []any{&model.KnowledgeDocument{}, &model.KnowledgeSource{}, &model.KnowledgeTask{}} {
			if err := tx.Where("base_id = ?", id).Delete(table).Error; err != nil {
				return err
			}
		}

		return tx.Create(purge).Error
	})

	return translate(err)
}

func (s *Store) RemoveKnowledgeBase(ctx context.Context, id string) error {
	err := s.db.WithContext(ctx).
		Where("id = ? AND status = ?", id, model.KnowledgeBaseDeleted).
		Delete(&model.KnowledgeBase{}).Error

	return translate(err)
}

func (s *Store) ListKnowledgeSources(ctx context.Context, baseID string) ([]model.KnowledgeSource, error) {
	var sources []model.KnowledgeSource

	err := s.db.WithContext(ctx).Where("base_id = ?", baseID).Order("created_at").Find(&sources).Error

	return sources, translate(err)
}

func (s *Store) GetKnowledgeSource(ctx context.Context, id string) (*model.KnowledgeSource, error) {
	var source model.KnowledgeSource
	if err := s.db.WithContext(ctx).First(&source, "id = ?", id).Error; err != nil {
		return nil, translate(err)
	}

	return &source, nil
}

func (s *Store) UploadSource(ctx context.Context, baseID string, now time.Time) (*model.KnowledgeSource, error) {
	var source model.KnowledgeSource

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		err := tx.Where("base_id = ? AND kind = ?", baseID, model.KnowledgeSourceUpload).First(&source).Error
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}

		source = model.KnowledgeSource{
			ID: uuid.NewString(), BaseID: baseID, Kind: model.KnowledgeSourceUpload,
			State: model.KnowledgeSourceReady, CreatedAt: now, UpdatedAt: now,
		}

		return tx.Create(&source).Error
	})
	if err != nil {
		return nil, translate(err)
	}

	return &source, nil
}

func (s *Store) ListKnowledgeDocuments(ctx context.Context, baseID string) ([]model.KnowledgeDocument, error) {
	var documents []model.KnowledgeDocument

	err := s.db.WithContext(ctx).Where("base_id = ?", baseID).Order("path").Find(&documents).Error

	return documents, translate(err)
}

func (s *Store) GetKnowledgeDocument(ctx context.Context, id string) (*model.KnowledgeDocument, error) {
	var document model.KnowledgeDocument
	if err := s.db.WithContext(ctx).First(&document, "id = ?", id).Error; err != nil {
		return nil, translate(err)
	}

	return &document, nil
}

func (s *Store) CountKnowledgeDocuments(ctx context.Context, baseID string) (int64, error) {
	var count int64

	err := s.db.WithContext(ctx).Model(&model.KnowledgeDocument{}).Where("base_id = ?", baseID).Count(&count).Error

	return count, translate(err)
}

func (s *Store) PutKnowledgeDocument(ctx context.Context, document *model.KnowledgeDocument, limit int, purgeSource func(baseID, documentID, sha string) string, now time.Time) (*model.KnowledgeDocument, error) {
	var saved model.KnowledgeDocument

	sha, size := document.PendingSHA256, document.PendingSize

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		err := tx.Where("source_id = ? AND path = ?", document.SourceID, document.Path).First(&saved).Error

		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			var count int64
			if err := tx.Model(&model.KnowledgeDocument{}).Where("base_id = ?", document.BaseID).Count(&count).Error; err != nil {
				return err
			}
			if count >= int64(limit) {
				return port.ErrLimitReached
			}

			saved = model.KnowledgeDocument{
				ID: uuid.NewString(), BaseID: document.BaseID, SourceID: document.SourceID, Path: document.Path,
				PendingSHA256: sha, PendingSize: size, Status: model.KnowledgeDocumentPending,
				CreatedAt: now, UpdatedAt: now,
			}
			if err := tx.Create(&saved).Error; err != nil {
				return err
			}
		case err != nil:
			return err
		default:
			switch {
			case saved.PendingSHA256 == sha:
				// On its way already.
				return nil
			case saved.SHA256 == sha && saved.PendingSHA256 == "":
				// Indexed already, nothing on its way. A version that
				// failed since is no longer the document's.
				if saved.FailedSHA256 == "" {
					return nil
				}

				failed := saved.FailedSHA256
				saved.FailedSHA256, saved.Error, saved.UpdatedAt = "", "", now

				if err := tx.Model(&model.KnowledgeDocument{}).Where("id = ?", saved.ID).
					Updates(map[string]any{"failed_sha256": "", "error": "", "updated_at": now}).Error; err != nil {
					return err
				}

				if failed == sha {
					return nil
				}

				return tx.Create(&model.KnowledgeTask{
					ID: uuid.NewString(), Kind: model.KnowledgeTaskPurge, BaseID: saved.BaseID,
					Sources: []string{purgeSource(saved.BaseID, saved.ID, failed)}, RunAfter: now, CreatedAt: now,
				}).Error
			case saved.SHA256 == sha:
				// Back to the indexed version: what was pending is
				// dropped, and its task purges what it indexed.
				saved.PendingSHA256, saved.PendingSize, saved.UpdatedAt = "", 0, now

				return tx.Model(&model.KnowledgeDocument{}).Where("id = ?", saved.ID).
					Updates(map[string]any{"pending_sha256": "", "pending_size": 0, "updated_at": now}).Error
			case saved.PendingSHA256 == "" && saved.FailedSHA256 == sha && saved.Error != model.KnowledgeErrorSourceUnreadable:
				// The same file fails the same way. A file its owner could
				// not read may be readable again.
				return nil
			}

			// A pending version replaced before its indexing is no longer
			// the document's. A task already indexing it purges it itself.
			replaced := saved.PendingSHA256
			if replaced != "" && replaced != saved.SHA256 && replaced != saved.FailedSHA256 {
				if err := tx.Create(&model.KnowledgeTask{
					ID: uuid.NewString(), Kind: model.KnowledgeTaskPurge, BaseID: saved.BaseID,
					Sources: []string{purgeSource(saved.BaseID, saved.ID, replaced)}, RunAfter: now, CreatedAt: now,
				}).Error; err != nil {
					return err
				}
			}

			saved.PendingSHA256, saved.PendingSize, saved.UpdatedAt = sha, size, now
			if saved.SHA256 == "" {
				saved.Status = model.KnowledgeDocumentPending
			}

			if err := tx.Model(&model.KnowledgeDocument{}).Where("id = ?", saved.ID).
				Updates(map[string]any{
					"pending_sha256": sha, "pending_size": size, "status": saved.Status, "updated_at": now,
				}).Error; err != nil {
				return err
			}

			// A task still waiting for an older pending version has
			// nothing left to do: one task per document waits at most.
			if err := tx.Where("document_id = ? AND kind = ? AND running = ?", saved.ID, model.KnowledgeTaskIndex, false).
				Delete(&model.KnowledgeTask{}).Error; err != nil {
				return err
			}
		}

		return tx.Create(&model.KnowledgeTask{
			ID: uuid.NewString(), Kind: model.KnowledgeTaskIndex, BaseID: saved.BaseID, DocumentID: saved.ID,
			SHA256: sha, RunAfter: now, CreatedAt: now,
		}).Error
	})
	if err != nil {
		return nil, translate(err)
	}

	return &saved, nil
}

func (s *Store) RemoveKnowledgeDocument(ctx context.Context, id string, purge *model.KnowledgeTask) error {
	if purge.ID == "" {
		purge.ID = uuid.NewString()
	}

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		result := tx.Where("id = ?", id).Delete(&model.KnowledgeDocument{})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return port.ErrNotFound
		}

		if len(purge.Sources) == 0 {
			return nil
		}

		return tx.Create(purge).Error
	})

	return translate(err)
}

func (s *Store) SettleKnowledgeDocument(ctx context.Context, baseID, documentID, sha, errorCode string, purgeSource func(sha string) string, now time.Time) (bool, error) {
	superseded := false

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var document model.KnowledgeDocument

		err := tx.First(&document, "id = ?", documentID).Error

		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			// The removal of the document purged what it knew of, not
			// what this task may have indexed since.
			superseded = true

			return tx.Create(&model.KnowledgeTask{
				ID: uuid.NewString(), Kind: model.KnowledgeTaskPurge, BaseID: baseID,
				Sources: []string{purgeSource(sha)}, RunAfter: now, CreatedAt: now,
			}).Error
		case err != nil:
			return err
		case document.PendingSHA256 != sha:
			superseded = true

			// The version is no longer pending. It may still be the one
			// searched.
			if document.SHA256 == sha {
				return nil
			}

			return tx.Create(&model.KnowledgeTask{
				ID: uuid.NewString(), Kind: model.KnowledgeTaskPurge, BaseID: document.BaseID,
				Sources: []string{purgeSource(sha)}, RunAfter: now, CreatedAt: now,
			}).Error
		}

		updates := map[string]any{"pending_sha256": "", "pending_size": 0, "updated_at": now}

		// The versions the document no longer refers to.
		var stale []string

		if document.FailedSHA256 != "" && document.FailedSHA256 != sha {
			stale = append(stale, document.FailedSHA256)
		}

		if errorCode != "" {
			updates["failed_sha256"], updates["error"] = sha, errorCode
			if document.SHA256 == "" {
				updates["status"] = model.KnowledgeDocumentFailed
			}
		} else {
			if document.SHA256 != "" && document.SHA256 != sha {
				stale = append(stale, document.SHA256)
			}
			updates["sha256"], updates["size"] = sha, document.PendingSize
			updates["status"] = model.KnowledgeDocumentReady
			updates["failed_sha256"], updates["error"] = "", ""
		}

		if err := tx.Model(&model.KnowledgeDocument{}).Where("id = ?", documentID).Updates(updates).Error; err != nil {
			return err
		}

		if len(stale) == 0 {
			return nil
		}

		purge := &model.KnowledgeTask{ID: uuid.NewString(), Kind: model.KnowledgeTaskPurge, BaseID: document.BaseID, RunAfter: now, CreatedAt: now}
		for _, version := range stale {
			purge.Sources = append(purge.Sources, purgeSource(version))
		}

		return tx.Create(purge).Error
	})

	return superseded, translate(err)
}

func (s *Store) ClaimKnowledgeTask(ctx context.Context, now time.Time) (*model.KnowledgeTask, error) {
	var task model.KnowledgeTask

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Two tasks never work on the same document at once: they
		// could index the same version twice.
		busy := tx.Model(&model.KnowledgeTask{}).Select("document_id").Where("running = ? AND document_id <> ''", true)

		if err := tx.Where("running = ? AND run_after <= ?", false, now).
			Where("document_id = '' OR document_id NOT IN (?)", busy).
			Order("run_after, created_at").First(&task).Error; err != nil {
			return err
		}

		result := tx.Model(&model.KnowledgeTask{}).Where("id = ? AND running = ?", task.ID, false).
			Updates(map[string]any{"running": true, "attempts": task.Attempts + 1})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}

		task.Running = true
		task.Attempts++

		return nil
	})
	if err != nil {
		return nil, translate(err)
	}

	return &task, nil
}

func (s *Store) RetryKnowledgeTask(ctx context.Context, id string, after time.Time) error {
	err := s.db.WithContext(ctx).Model(&model.KnowledgeTask{}).Where("id = ?", id).
		Updates(map[string]any{"running": false, "run_after": after}).Error

	return translate(err)
}

func (s *Store) DeleteKnowledgeTask(ctx context.Context, id string) error {
	return translate(s.db.WithContext(ctx).Where("id = ?", id).Delete(&model.KnowledgeTask{}).Error)
}

func (s *Store) ReleaseKnowledgeTasks(ctx context.Context) error {
	err := s.db.WithContext(ctx).Model(&model.KnowledgeTask{}).Where("running = ?", true).
		Update("running", false).Error

	return translate(err)
}

func (s *Store) CreateKnowledgeSource(ctx context.Context, source *model.KnowledgeSource) error {
	if source.ID == "" {
		source.ID = uuid.NewString()
	}

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var count int64

		// A base being deleted takes no source.
		if err := tx.Model(&model.KnowledgeBase{}).Where("id = ? AND status = ?", source.BaseID, model.KnowledgeBaseActive).
			Count(&count).Error; err != nil {
			return err
		}
		if count == 0 {
			return gorm.ErrRecordNotFound
		}

		if err := tx.Model(&model.KnowledgeSource{}).
			Where("base_id = ? AND kind = ? AND workspace_id = ? AND prefix = ?", source.BaseID, source.Kind, source.WorkspaceID, source.Prefix).
			Count(&count).Error; err != nil {
			return err
		}
		if count > 0 {
			return port.ErrConflict
		}

		return tx.Create(source).Error
	})

	return translate(err)
}

func (s *Store) SaveKnowledgeSource(ctx context.Context, source *model.KnowledgeSource) error {
	err := s.db.WithContext(ctx).Model(&model.KnowledgeSource{}).Where("id = ?", source.ID).
		Updates(map[string]any{
			"revision": source.Revision, "state": source.State, "reason": source.Reason, "updated_at": source.UpdatedAt,
		}).Error

	return translate(err)
}

func (s *Store) DeleteKnowledgeSource(ctx context.Context, id string, purgeSource func(documentID, sha string) string, now time.Time) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var source model.KnowledgeSource
		if err := tx.First(&source, "id = ?", id).Error; err != nil {
			return err
		}

		var documents []model.KnowledgeDocument
		if err := tx.Where("source_id = ?", id).Find(&documents).Error; err != nil {
			return err
		}

		purge := &model.KnowledgeTask{ID: uuid.NewString(), Kind: model.KnowledgeTaskPurge, BaseID: source.BaseID, RunAfter: now, CreatedAt: now}
		for _, document := range documents {
			for _, sha := range []string{document.SHA256, document.PendingSHA256, document.FailedSHA256} {
				if sha != "" {
					purge.Sources = append(purge.Sources, purgeSource(document.ID, sha))
				}
			}
		}

		if err := tx.Where("source_id = ?", id).Delete(&model.KnowledgeDocument{}).Error; err != nil {
			return err
		}

		if err := tx.Where("id = ?", id).Delete(&model.KnowledgeSource{}).Error; err != nil {
			return err
		}

		if len(purge.Sources) == 0 {
			return nil
		}

		return tx.Create(purge).Error
	})

	return translate(err)
}

func (s *Store) ScheduleWorkspaceSources(ctx context.Context, workspaceID string, at time.Time) error {
	err := s.db.WithContext(ctx).Model(&model.KnowledgeSource{}).
		Where("workspace_id = ? AND kind = ? AND (sync_after IS NULL OR sync_after > ?)", workspaceID, model.KnowledgeSourceWorkspace, at).
		Update("sync_after", at).Error

	return translate(err)
}

func (s *Store) ScheduleKnowledgeSource(ctx context.Context, id string, at time.Time) error {
	result := s.db.WithContext(ctx).Model(&model.KnowledgeSource{}).Where("id = ?", id).Update("sync_after", at)
	if result.Error != nil {
		return translate(result.Error)
	}
	if result.RowsAffected == 0 {
		return errors.WithStack(port.ErrNotFound)
	}

	return nil
}

func (s *Store) ScheduleFollowingSources(ctx context.Context, at time.Time) error {
	err := s.db.WithContext(ctx).Model(&model.KnowledgeSource{}).
		Where("kind = ? AND state <> ? AND sync_after IS NULL", model.KnowledgeSourceWorkspace, model.KnowledgeSourceSuspended).
		Update("sync_after", at).Error

	return translate(err)
}

func (s *Store) KnowledgeObjectUsed(ctx context.Context, baseID, sha string) (bool, error) {
	var count int64

	err := s.db.WithContext(ctx).Model(&model.KnowledgeDocument{}).
		Where("base_id = ? AND (sha256 = ? OR pending_sha256 = ? OR failed_sha256 = ?)", baseID, sha, sha, sha).
		Count(&count).Error

	return count > 0, translate(err)
}

func (s *Store) ClaimDueKnowledgeSource(ctx context.Context, now time.Time) (*model.KnowledgeSource, error) {
	var source model.KnowledgeSource

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("sync_after IS NOT NULL AND sync_after <= ?", now).
			Order("sync_after").First(&source).Error; err != nil {
			return err
		}

		result := tx.Model(&model.KnowledgeSource{}).Where("id = ? AND sync_after = ?", source.ID, source.SyncAfter).
			Update("sync_after", nil)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}

		source.SyncAfter = nil

		return nil
	})
	if err != nil {
		return nil, translate(err)
	}

	return &source, nil
}

func (s *Store) ListSourceDocuments(ctx context.Context, sourceID string) ([]model.KnowledgeDocument, error) {
	var documents []model.KnowledgeDocument

	err := s.db.WithContext(ctx).Where("source_id = ?", sourceID).Order("path").Find(&documents).Error

	return documents, translate(err)
}

func (s *Store) ResetKnowledgeBase(ctx context.Context, baseID, collectionID string, now time.Time) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		result := tx.Model(&model.KnowledgeBase{}).Where("id = ? AND status = ?", baseID, model.KnowledgeBaseActive).
			Updates(map[string]any{"collection_id": collectionID, "updated_at": now})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return port.ErrNotFound
		}

		if err := tx.Where("base_id = ? AND kind = ?", baseID, model.KnowledgeTaskIndex).Delete(&model.KnowledgeTask{}).Error; err != nil {
			return err
		}

		var documents []model.KnowledgeDocument
		if err := tx.Where("base_id = ?", baseID).Find(&documents).Error; err != nil {
			return err
		}

		for _, document := range documents {
			sha, size := document.PendingSHA256, document.PendingSize
			if sha == "" {
				sha, size = document.SHA256, document.Size
			}

			if sha == "" {
				// A version that failed: it fails again on the next
				// deposit, not here.
				continue
			}

			if err := tx.Model(&model.KnowledgeDocument{}).Where("id = ?", document.ID).Updates(map[string]any{
				"sha256": "", "size": 0, "pending_sha256": sha, "pending_size": size,
				"status": model.KnowledgeDocumentPending, "failed_sha256": "", "error": "", "updated_at": now,
			}).Error; err != nil {
				return err
			}

			if err := tx.Create(&model.KnowledgeTask{
				ID: uuid.NewString(), Kind: model.KnowledgeTaskIndex, BaseID: baseID, DocumentID: document.ID,
				SHA256: sha, RunAfter: now, CreatedAt: now,
			}).Error; err != nil {
				return err
			}
		}

		return tx.Model(&model.KnowledgeSource{}).Where("base_id = ? AND kind = ?", baseID, model.KnowledgeSourceWorkspace).
			Update("sync_after", now).Error
	})

	return translate(err)
}
