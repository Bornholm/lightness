package gorm

import (
	"context"
	"gorm.io/gorm/clause"
	"slices"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/google/uuid"
	"github.com/pkg/errors"
	"gorm.io/gorm"
)

func (s *Store) ListStorages(ctx context.Context) ([]model.StorageLocation, error) {
	var locations []model.StorageLocation
	if err := s.db.WithContext(ctx).Where("owner_id = ?", "").Order("name").Find(&locations).Error; err != nil {
		return nil, translate(err)
	}

	return locations, nil
}

func (s *Store) ListUserStorages(ctx context.Context, ownerID string) ([]model.StorageLocation, error) {
	if ownerID == "" {
		return nil, errors.Wrap(port.ErrInvalid, "a personal location has an owner")
	}

	var locations []model.StorageLocation
	if err := s.db.WithContext(ctx).Where("owner_id = ?", ownerID).Order("name").Order("id").Find(&locations).Error; err != nil {
		return nil, translate(err)
	}

	return locations, nil
}

// CreateUserStorage counts and inserts in one transaction, so that two
// creations at once cannot both pass the limit on SQLite, which runs one
// transaction at a time.
func (s *Store) CreateUserStorage(ctx context.Context, location *model.StorageLocation, limit int) error {
	if location.OwnerID == "" {
		return errors.Wrap(port.ErrInvalid, "a personal location has an owner")
	}

	if location.ID == "" {
		location.ID = uuid.NewString()
	}

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var count int64

		if err := tx.Model(&model.StorageLocation{}).Where("owner_id = ?", location.OwnerID).Count(&count).Error; err != nil {
			return err
		}
		if count >= int64(limit) {
			return port.ErrLimitReached
		}

		return tx.Create(location).Error
	})

	return translate(err)
}

func (s *Store) GetStorage(ctx context.Context, id string) (*model.StorageLocation, error) {
	var location model.StorageLocation
	if err := s.db.WithContext(ctx).First(&location, "id = ?", id).Error; err != nil {
		return nil, translate(err)
	}

	return &location, nil
}

func (s *Store) SaveStorage(ctx context.Context, location *model.StorageLocation) error {
	if location.ID == "" {
		location.ID = uuid.NewString()
	}

	return translate(s.db.WithContext(ctx).Save(location).Error)
}

// DeleteStorage removes the record of a location. It never touches the
// objects, and refuses while a workspace still lives there.
func (s *Store) DeleteStorage(ctx context.Context, id string) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var count int64

		err := tx.Model(&model.Workspace{}).
			Where("storage_id = ? AND status <> ?", id, model.WorkspaceDeleted).Count(&count).Error
		if err != nil {
			return err
		}
		if count > 0 {
			return port.ErrConflict
		}

		return tx.Delete(&model.StorageLocation{}, "id = ?", id).Error
	})

	return translate(err)
}

func (s *Store) CreateWorkspace(ctx context.Context, workspace *model.Workspace) error {
	return translate(s.db.WithContext(ctx).Create(workspace).Error)
}

func (s *Store) GetWorkspace(ctx context.Context, id string) (*model.Workspace, error) {
	var workspace model.Workspace
	if err := s.db.WithContext(ctx).First(&workspace, "id = ?", id).Error; err != nil {
		return nil, translate(err)
	}

	return &workspace, nil
}

func (s *Store) ListWorkspaces(ctx context.Context, ownerID string) ([]model.Workspace, error) {
	var workspaces []model.Workspace

	err := s.db.WithContext(ctx).
		Where("owner_id = ? AND status = ?", ownerID, model.WorkspaceActive).
		Order("updated_at DESC").Find(&workspaces).Error
	if err != nil {
		return nil, translate(err)
	}

	return workspaces, nil
}

func (s *Store) ListWorkspacesByStatus(ctx context.Context, status model.WorkspaceStatus) ([]model.Workspace, error) {
	var workspaces []model.Workspace
	if err := s.db.WithContext(ctx).Where("status = ?", status).Order("updated_at DESC").Find(&workspaces).Error; err != nil {
		return nil, translate(err)
	}

	return workspaces, nil
}

// UpdateWorkspace only writes the descriptive columns. The revision and the
// lease have their own conditional updates and must not be overwritten by a
// stale copy of the row.
func (s *Store) UpdateWorkspace(ctx context.Context, workspace *model.Workspace) error {
	// Select writes the zero values too.
	result := s.db.WithContext(ctx).Model(&model.Workspace{}).Where("id = ?", workspace.ID).
		Select("name", "model_id", "status", "deleted_at", "updated_at").
		Updates(&model.Workspace{
			Name:      workspace.Name,
			ModelID:   workspace.ModelID,
			Status:    workspace.Status,
			DeletedAt: workspace.DeletedAt,
			UpdatedAt: workspace.UpdatedAt,
		})
	if result.Error != nil {
		return translate(result.Error)
	}
	if result.RowsAffected == 0 {
		return errors.WithStack(port.ErrNotFound)
	}

	return nil
}

func (s *Store) ChooseWorkspaceObjects(ctx context.Context, before, after *model.Workspace) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockIdle(tx, before.ID); err != nil {
			return err
		}

		var now model.Workspace
		if err := tx.First(&now, "id = ?", before.ID).Error; err != nil {
			return err
		}
		if now.ModelID != before.ModelID || !slices.Equal(now.ExcludedObjects, before.ExcludedObjects) || !slices.Equal(now.IncludedObjects, before.IncludedObjects) {
			return port.ErrConflict
		}

		return tx.Model(&model.Workspace{}).Where("id = ?", before.ID).
			Select("excluded_objects", "included_objects", "model_id", "updated_at").
			Updates(&model.Workspace{
				ExcludedObjects: after.ExcludedObjects, IncludedObjects: after.IncludedObjects, ModelID: after.ModelID, UpdatedAt: after.UpdatedAt,
			}).Error
	})

	return translate(err)
}

func (s *Store) PublishRevision(ctx context.Context, revision *model.Revision, baseRevision int, leaseEpoch int64, activate bool) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		updates := map[string]any{
			"revision":   revision.Number,
			"used_bytes": revision.Bytes,
			"updated_at": revision.CreatedAt,
		}

		expected := model.WorkspaceActive
		if activate {
			expected = model.WorkspaceCreating
			updates["status"] = model.WorkspaceActive
		}

		// The whole point of the transaction: the pointer moves only if
		// nobody moved it, took the lease or deleted the workspace since
		// the caller looked.
		result := tx.Model(&model.Workspace{}).
			Where("id = ? AND revision = ? AND lease_epoch = ? AND status = ?", revision.WorkspaceID, baseRevision, leaseEpoch, expected).
			Updates(updates)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return port.ErrConflict
		}

		return tx.Create(revision).Error
	})

	return translate(err)
}

func (s *Store) GetRevision(ctx context.Context, workspaceID string, number int) (*model.Revision, error) {
	var revision model.Revision

	err := s.db.WithContext(ctx).First(&revision, "workspace_id = ? AND number = ?", workspaceID, number).Error
	if err != nil {
		return nil, translate(err)
	}

	return &revision, nil
}

func (s *Store) FindRevisionByOperation(ctx context.Context, workspaceID, operationID string) (*model.Revision, error) {
	var revision model.Revision

	err := s.db.WithContext(ctx).First(&revision, "workspace_id = ? AND operation_id = ?", workspaceID, operationID).Error
	if err != nil {
		return nil, translate(err)
	}

	return &revision, nil
}

func (s *Store) AcquireLease(ctx context.Context, workspaceID, holder string, takeover bool, now, staleBefore time.Time) (*model.Workspace, error) {
	var workspace model.Workspace

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.First(&workspace, "id = ?", workspaceID).Error; err != nil {
			return err
		}

		// What was read decides, and the update below only applies if
		// it is still true: two tabs asking at once must not both be
		// told they hold the lease.
		seenEpoch, seenHolder := workspace.LeaseEpoch, workspace.LeaseHolder

		free := workspace.LeaseHolder == "" || workspace.LeaseSeenAt.Before(staleBefore)

		switch {
		case workspace.LeaseHolder == holder:
			workspace.LeaseSeenAt = now
		case free || takeover:
			// A new holder means a new epoch: whatever the previous
			// holder still has in flight is now refused.
			workspace.LeaseEpoch++
			workspace.LeaseHolder = holder
			workspace.LeaseSeenAt = now
		default:
			return nil
		}

		result := tx.Model(&model.Workspace{}).
			Where("id = ? AND lease_epoch = ? AND lease_holder = ?", workspaceID, seenEpoch, seenHolder).
			Updates(map[string]any{
				"lease_epoch":   workspace.LeaseEpoch,
				"lease_holder":  workspace.LeaseHolder,
				"lease_seen_at": workspace.LeaseSeenAt,
			})
		if result.Error != nil {
			return result.Error
		}

		if result.RowsAffected == 0 {
			// Somebody else got there first: answer with what is true
			// now, and the caller sees it does not hold the lease.
			return tx.First(&workspace, "id = ?", workspaceID).Error
		}

		return nil
	})
	if err != nil {
		return nil, translate(err)
	}

	return &workspace, nil
}

func (s *Store) TouchLease(ctx context.Context, workspaceID, holder string, now time.Time) error {
	err := s.db.WithContext(ctx).Model(&model.Workspace{}).
		Where("id = ? AND lease_holder = ?", workspaceID, holder).
		Update("lease_seen_at", now).Error

	return translate(err)
}

func (s *Store) ListTemplates(ctx context.Context) ([]model.WorkspaceTemplate, error) {
	var all []model.WorkspaceTemplate
	if err := s.db.WithContext(ctx).Order("name, version DESC").Find(&all).Error; err != nil {
		return nil, translate(err)
	}

	// Latest version of each key.
	seen := map[string]bool{}
	latest := make([]model.WorkspaceTemplate, 0, len(all))

	for _, template := range all {
		if !seen[template.Key] {
			seen[template.Key] = true
			latest = append(latest, template)
		}
	}

	return latest, nil
}

func (s *Store) PublishedTemplate(ctx context.Context, key string) (*model.WorkspaceTemplate, error) {
	var template model.WorkspaceTemplate

	err := s.db.WithContext(ctx).Where("key = ? AND status = ?", key, model.StatusPublished).
		Order("version DESC").First(&template).Error
	if err != nil {
		return nil, translate(err)
	}

	return &template, nil
}

func (s *Store) GetTemplate(ctx context.Context, key string, version int) (*model.WorkspaceTemplate, error) {
	var template model.WorkspaceTemplate
	if err := s.db.WithContext(ctx).First(&template, "key = ? AND version = ?", key, version).Error; err != nil {
		return nil, translate(err)
	}

	return &template, nil
}

func (s *Store) PublishTemplate(ctx context.Context, template *model.WorkspaceTemplate) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var last int

		err := tx.Model(&model.WorkspaceTemplate{}).Where("key = ?", template.Key).
			Select("COALESCE(MAX(version), 0)").Scan(&last).Error
		if err != nil {
			return err
		}

		template.Version = last + 1
		template.Status = model.StatusPublished

		return tx.Create(template).Error
	})

	return translate(err)
}

func (s *Store) DeleteTemplate(ctx context.Context, key string) error {
	return translate(s.db.WithContext(ctx).Delete(&model.WorkspaceTemplate{}, "key = ?", key).Error)
}

func (s *Store) FolderOverlaps(ctx context.Context, storageID, folder string, ancestors []string) (bool, error) {
	// A deleted workspace keeps its folder until its cleanup removed it,
	// and ReleaseFolder forgot it: until then, its files are there.
	query := s.db.WithContext(ctx).Model(&model.Workspace{}).Where("storage_id = ?", storageID)

	// A folder is made of slugs: no wildcard of LIKE in it.
	inside := s.db.Where("folder LIKE ?", folder+"/%")
	if len(ancestors) > 0 {
		inside = inside.Or("folder IN ?", ancestors)
	}

	var count int64
	if err := query.Where(inside).Count(&count).Error; err != nil {
		return false, translate(err)
	}

	return count > 0, nil
}

func (s *Store) ReleaseFolder(ctx context.Context, workspaceID string) error {
	return translate(s.db.WithContext(ctx).Model(&model.Workspace{}).Where("id = ?", workspaceID).Update("folder", nil).Error)
}

func (s *Store) ListSyncEntries(ctx context.Context, workspaceID string) ([]model.WorkspaceSyncEntry, error) {
	var entries []model.WorkspaceSyncEntry
	if err := s.db.WithContext(ctx).Where("workspace_id = ?", workspaceID).Order("path").Find(&entries).Error; err != nil {
		return nil, translate(err)
	}

	return entries, nil
}

func (s *Store) SaveSyncEntries(ctx context.Context, entries []model.WorkspaceSyncEntry) error {
	if len(entries) == 0 {
		return nil
	}

	return translate(s.db.WithContext(ctx).Clauses(clause.OnConflict{UpdateAll: true}).CreateInBatches(entries, 200).Error)
}

func (s *Store) DeleteSyncEntries(ctx context.Context, workspaceID string, paths []string) error {
	// Bounded batches: a database caps the number of parameters.
	for start := 0; start < len(paths); start += 500 {
		batch := paths[start:min(start+500, len(paths))]
		if err := s.db.WithContext(ctx).Where("workspace_id = ? AND path IN ?", workspaceID, batch).Delete(&model.WorkspaceSyncEntry{}).Error; err != nil {
			return translate(err)
		}
	}

	return nil
}

func (s *Store) SyncContentHanded(ctx context.Context, workspaceID, sha string) (bool, error) {
	var count int64

	err := s.db.WithContext(ctx).Model(&model.WorkspaceSyncEntry{}).Where("workspace_id = ? AND seen_sha256 = ?", workspaceID, sha).Limit(1).Count(&count).Error

	return count > 0, translate(err)
}

func (s *Store) ClearSyncEntries(ctx context.Context, workspaceID string) error {
	return translate(s.db.WithContext(ctx).Where("workspace_id = ?", workspaceID).Delete(&model.WorkspaceSyncEntry{}).Error)
}
