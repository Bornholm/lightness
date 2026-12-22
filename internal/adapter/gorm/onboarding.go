package gorm

import (
	"context"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func (s *Store) OnboardingSteps(ctx context.Context, userID string) (map[model.OnboardingStep]time.Time, error) {
	var rows []model.UserOnboarding
	if err := s.db.WithContext(ctx).Find(&rows, "user_id = ?", userID).Error; err != nil {
		return nil, translate(err)
	}

	steps := make(map[model.OnboardingStep]time.Time, len(rows))
	for _, row := range rows {
		steps[row.Step] = row.At
	}

	return steps, nil
}

func (s *Store) AddOnboardingStep(ctx context.Context, userID string, step model.OnboardingStep, at time.Time) error {
	return translate(addOnboardingStep(s.db.WithContext(ctx), userID, step, at))
}

func addOnboardingStep(db *gorm.DB, userID string, step model.OnboardingStep, at time.Time) error {
	row := &model.UserOnboarding{UserID: userID, Step: step, At: at}

	return db.Clauses(clause.OnConflict{DoNothing: true}).Create(row).Error
}

func (s *Store) SwapOnboardingStep(ctx context.Context, userID string, add, remove model.OnboardingStep, at time.Time) error {
	return translate(s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := addOnboardingStep(tx, userID, add, at); err != nil {
			return err
		}

		return tx.Delete(&model.UserOnboarding{}, "user_id = ? AND step = ?", userID, remove).Error
	}))
}

func (s *Store) RemoveOnboardingSteps(ctx context.Context, userID string, steps ...model.OnboardingStep) error {
	query := s.db.WithContext(ctx).Where("user_id = ?", userID)
	if len(steps) > 0 {
		query = query.Where("step IN ?", steps)
	}

	return translate(query.Delete(&model.UserOnboarding{}).Error)
}

func (s *Store) InstanceSetting(ctx context.Context, key string) (string, error) {
	var rows []model.InstanceSetting
	if err := s.db.WithContext(ctx).Limit(1).Find(&rows, clause.Eq{Column: clause.PrimaryColumn, Value: key}).Error; err != nil {
		return "", translate(err)
	}

	if len(rows) == 0 {
		return "", nil
	}

	return rows[0].Value, nil
}

func (s *Store) SaveInstanceSetting(ctx context.Context, key, value string) error {
	return translate(s.db.WithContext(ctx).Clauses(clause.OnConflict{UpdateAll: true}).Create(&model.InstanceSetting{Key: key, Value: value}).Error)
}

// migrateOnboarding creates the table of the first steps. Whoever already has
// a workspace at that time knows the tool: they get neither the list nor the
// tour, and what they did counts as done.
func migrateOnboarding(db *gorm.DB) error {
	if db.Migrator().HasTable(&model.UserOnboarding{}) {
		return nil
	}

	return errors.WithStack(db.Transaction(func(tx *gorm.DB) error {
		if err := tx.AutoMigrate(&model.UserOnboarding{}); err != nil {
			return errors.WithStack(err)
		}

		var owners []string
		if err := tx.Model(&model.Workspace{}).Distinct().Pluck("owner_id", &owners).Error; err != nil {
			return errors.WithStack(err)
		}

		now := time.Now()
		rows := make([]model.UserOnboarding, 0, 6*len(owners))

		for _, owner := range owners {
			for _, step := range []model.OnboardingStep{
				model.OnboardingWorkspace, model.OnboardingModel, model.OnboardingMessage, model.OnboardingFile,
				model.OnboardingTour, model.OnboardingHidden,
			} {
				rows = append(rows, model.UserOnboarding{UserID: owner, Step: step, At: now})
			}
		}

		if len(rows) == 0 {
			return nil
		}

		// Another process that starts at the same time may do the same.
		return errors.WithStack(tx.Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(rows, 200).Error)
	}))
}

var _ port.OnboardingStore = &Store{}
