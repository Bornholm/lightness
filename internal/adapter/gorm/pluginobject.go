package gorm

import (
	"context"
	"slices"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/google/uuid"
	"github.com/pkg/errors"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var _ port.PluginObjectStore = (*Store)(nil)

func (s *Store) ListPluginObjects(ctx context.Context, pluginID string) ([]model.PluginObject, error) {
	var objects []model.PluginObject
	if err := s.db.WithContext(ctx).Where("plugin_id = ?", pluginID).Order("name").Order("id").Find(&objects).Error; err != nil {
		return nil, translate(err)
	}

	return objects, nil
}

func (s *Store) ListAllPluginObjects(ctx context.Context) ([]model.PluginObject, error) {
	var objects []model.PluginObject
	if err := s.db.WithContext(ctx).Order("name").Order("id").Find(&objects).Error; err != nil {
		return nil, translate(err)
	}

	return objects, nil
}

func (s *Store) GetPluginObject(ctx context.Context, id string) (*model.PluginObject, error) {
	var object model.PluginObject
	if err := s.db.WithContext(ctx).First(&object, "id = ?", id).Error; err != nil {
		return nil, translate(err)
	}

	return &object, nil
}

func (s *Store) GetPluginObjects(ctx context.Context, ids []string) (map[string]model.PluginObject, error) {
	var rows []model.PluginObject
	if err := s.db.WithContext(ctx).Where("id IN ?", ids).Find(&rows).Error; err != nil {
		return nil, translate(err)
	}

	objects := make(map[string]model.PluginObject, len(rows))
	for _, row := range rows {
		objects[row.ID] = row
	}

	return objects, nil
}

func (s *Store) SavePluginObject(ctx context.Context, object *model.PluginObject) error {
	if object.ID == "" {
		object.ID = uuid.NewString()
	}

	return translate(s.db.WithContext(ctx).Save(object).Error)
}

// CreateUserPluginObject counts and inserts in one transaction, as
// CreateUserStorage does.
func (s *Store) CreateUserPluginObject(ctx context.Context, object *model.PluginObject, limit int) error {
	if object.OwnerID == "" {
		return errors.Wrap(port.ErrInvalid, "a personal object has an owner")
	}
	if object.ID == "" {
		object.ID = uuid.NewString()
	}

	return translate(s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var count int64
		if err := tx.Model(&model.PluginObject{}).Where("plugin_id = ? AND owner_id = ?", object.PluginID, object.OwnerID).Count(&count).Error; err != nil {
			return err
		}
		if count >= int64(limit) {
			return port.ErrLimitReached
		}

		return tx.Create(object).Error
	}))
}

func (s *Store) OwnsPluginObjects(ctx context.Context, pluginID, objectType, ownerID string) (bool, error) {
	var count int64
	err := s.db.WithContext(ctx).Model(&model.PluginObject{}).
		Where("plugin_id = ? AND type = ? AND owner_id = ?", pluginID, objectType, ownerID).Limit(1).Count(&count).Error

	return count > 0, translate(err)
}

func (s *Store) DeletePluginObject(ctx context.Context, id string) error {
	return translate(s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// The rule may be newer than the last use.
		var object model.PluginObject
		if err := tx.Where("id = ?", id).Limit(1).Find(&object).Error; err != nil {
			return err
		}
		if object.ID != "" {
			if err := tx.Model(&model.ObjectUse{}).Where("object_id = ?", id).Select("name", "models").
				Updates(&model.ObjectUse{Name: object.Name, Models: object.Models}).Error; err != nil {
				return err
			}
		}

		if err := tx.Delete(&model.PluginObjectState{}, "object_id = ?", id).Error; err != nil {
			return err
		}

		return tx.Delete(&model.PluginObject{}, "id = ?", id).Error
	}))
}

func (s *Store) PluginObjectStates(ctx context.Context, pluginID string) (map[string]model.PluginObjectState, error) {
	var rows []model.PluginObjectState

	ids := s.db.Model(&model.PluginObject{}).Select("id").Where("plugin_id = ?", pluginID)
	if err := s.db.WithContext(ctx).Where("object_id IN (?)", ids).Find(&rows).Error; err != nil {
		return nil, translate(err)
	}

	states := make(map[string]model.PluginObjectState, len(rows))
	for _, row := range rows {
		states[row.ObjectID] = row
	}

	return states, nil
}

func (s *Store) ReportPluginObject(ctx context.Context, state *model.PluginObjectState) error {
	return translate(s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var count int64
		if err := tx.Model(&model.PluginObject{}).Where("id = ?", state.ObjectID).Count(&count).Error; err != nil || count == 0 {
			return err
		}

		// An answer is for one request. Once a report no longer makes that
		// request, the same key made again later needs an answer of its own.
		err := tx.Model(&model.PluginObjectState{}).
			Where("object_id = ? AND confirmed <> ?", state.ObjectID, state.ConfirmKey).Update("confirmed", "").Error
		if err != nil {
			return err
		}

		return tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "object_id"}},
			DoUpdates: clause.AssignmentColumns([]string{"state", "message", "counters", "confirm_key", "confirm_message", "reported_at"}),
		}).Create(state).Error
	}))
}

func (s *Store) ConfirmPluginObject(ctx context.Context, id, key string) error {
	res := s.db.WithContext(ctx).Model(&model.PluginObjectState{}).
		Where("object_id = ? AND confirm_key = ? AND confirm_key <> ''", id, key).Update("confirmed", key)
	if res.Error != nil {
		return translate(res.Error)
	}
	if res.RowsAffected == 0 {
		return port.ErrConflict
	}

	return nil
}

func (s *Store) RecordObjectUses(ctx context.Context, uses []model.ObjectUse) error {
	return translate(s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error { return recordUses(tx, uses) }))
}

func recordUses(tx *gorm.DB, uses []model.ObjectUse) error {
	for _, use := range uses {
		var count int64
		if err := tx.Model(&model.PluginObject{}).Where("id = ?", use.ObjectID).Count(&count).Error; err != nil {
			return err
		}

		conflict := clause.OnConflict{UpdateAll: true}
		if count == 0 {
			// The deletion wrote the last rule of the object: it stays.
			conflict = clause.OnConflict{
				Columns:   []clause.Column{{Name: "workspace_id"}, {Name: "object_id"}},
				DoUpdates: clause.AssignmentColumns([]string{"used_at"}),
			}
		}
		if err := tx.Clauses(conflict).Create(&use).Error; err != nil {
			return err
		}
	}

	return nil
}

// lastReset returns the last reset of a conversation, nil without one.
func lastReset(tx *gorm.DB, workspaceID string) (*model.Compaction, error) {
	var resets []model.Compaction
	err := tx.Where("workspace_id = ? AND strategy = ?", workspaceID, model.CompactionReset).
		Order("up_to_seq DESC, created_at DESC").Limit(1).Find(&resets).Error
	if err != nil || len(resets) == 0 {
		return nil, err
	}

	return &resets[0], nil
}

func (s *Store) ListObjectUses(ctx context.Context, workspaceID string) ([]model.ObjectUse, error) {
	var uses []model.ObjectUse
	if err := s.db.WithContext(ctx).Where("workspace_id = ?", workspaceID).Order("object_id").Find(&uses).Error; err != nil {
		return nil, translate(err)
	}
	if len(uses) == 0 {
		return nil, nil
	}

	// A message edited from before a reset takes the reset away: the
	// conversation holds again what it held.
	reset, err := lastReset(s.db.WithContext(ctx), workspaceID)
	if err != nil {
		return nil, translate(err)
	}
	if reset != nil {
		uses = slices.DeleteFunc(uses, func(use model.ObjectUse) bool { return !use.UsedAt.After(reset.CreatedAt) })
	}

	return uses, nil
}

func (s *Store) GetPluginJob(ctx context.Context, pluginID string) (*model.PluginJob, error) {
	var job model.PluginJob
	if err := s.db.WithContext(ctx).First(&job, "plugin_id = ?", pluginID).Error; err != nil {
		return nil, translate(err)
	}

	return &job, nil
}

func (s *Store) SavePluginJob(ctx context.Context, job *model.PluginJob) error {
	return translate(s.db.WithContext(ctx).Save(job).Error)
}
