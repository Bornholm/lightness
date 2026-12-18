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

func (s *Store) ListRoles(ctx context.Context) ([]model.Role, error) {
	var roles []model.Role
	if err := s.db.WithContext(ctx).Order("name").Find(&roles).Error; err != nil {
		return nil, translate(err)
	}

	return roles, nil
}

func (s *Store) SaveRole(ctx context.Context, role *model.Role) error {
	if role.Name == "" {
		return errors.WithStack(port.ErrInvalid)
	}

	return translate(s.db.WithContext(ctx).Save(role).Error)
}

func (s *Store) DeleteRole(ctx context.Context, name string) error {
	return translate(s.db.WithContext(ctx).Delete(&model.Role{}, "name = ?", name).Error)
}

func (s *Store) PublishedAffiliation(ctx context.Context) (*model.AffiliationRuleSet, error) {
	return s.affiliation(s.db.WithContext(ctx), model.StatusPublished)
}

func (s *Store) DraftAffiliation(ctx context.Context) (*model.AffiliationRuleSet, error) {
	return s.affiliation(s.db.WithContext(ctx), model.StatusDraft)
}

func (s *Store) affiliation(tx *gorm.DB, status model.RuleSetStatus) (*model.AffiliationRuleSet, error) {
	var set model.AffiliationRuleSet
	if err := tx.Where("status = ?", status).Order("version DESC").First(&set).Error; err != nil {
		return nil, translate(err)
	}

	return &set, nil
}

func (s *Store) SaveAffiliationDraft(ctx context.Context, rules []model.AffiliationRule, now time.Time) (*model.AffiliationRuleSet, error) {
	var draft *model.AffiliationRuleSet

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		existing, err := s.affiliation(tx, model.StatusDraft)
		switch {
		case err == nil:
			draft = existing
		case errors.Is(err, port.ErrNotFound):
			var last int
			if err := tx.Model(&model.AffiliationRuleSet{}).Select("COALESCE(MAX(version), 0)").Scan(&last).Error; err != nil {
				return err
			}
			draft = &model.AffiliationRuleSet{Version: last + 1, Status: model.StatusDraft}
		default:
			return err
		}

		draft.Rules = rules
		draft.UpdatedAt = now

		return tx.Save(draft).Error
	})
	if err != nil {
		return nil, translate(err)
	}

	return draft, nil
}

func (s *Store) PublishAffiliationDraft(ctx context.Context, by string, now time.Time) (*model.AffiliationRuleSet, error) {
	var draft *model.AffiliationRuleSet

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		existing, err := s.affiliation(tx, model.StatusDraft)
		if err != nil {
			return err
		}

		draft = existing
		draft.Status = model.StatusPublished
		draft.PublishedAt = &now
		draft.PublishedBy = by
		draft.UpdatedAt = now

		return tx.Save(draft).Error
	})
	if err != nil {
		return nil, translate(err)
	}

	return draft, nil
}

func (s *Store) PublishedPolicy(ctx context.Context, scope model.PolicyScope, role string) (*model.Policy, error) {
	return s.policy(s.db.WithContext(ctx), scope, role, model.StatusPublished)
}

func (s *Store) DraftPolicy(ctx context.Context, scope model.PolicyScope, role string) (*model.Policy, error) {
	return s.policy(s.db.WithContext(ctx), scope, role, model.StatusDraft)
}

func (s *Store) policy(tx *gorm.DB, scope model.PolicyScope, role string, status model.RuleSetStatus) (*model.Policy, error) {
	if scope == model.ScopeInstance {
		role = ""
	}

	var policy model.Policy
	err := tx.Where("scope = ? AND role = ? AND status = ?", scope, role, status).Order("version DESC").First(&policy).Error
	if err != nil {
		return nil, translate(err)
	}

	return &policy, nil
}

func (s *Store) SavePolicyDraft(ctx context.Context, scope model.PolicyScope, role string, doc model.PolicyDocument, now time.Time) (*model.Policy, error) {
	if scope == model.ScopeInstance {
		role = ""
	} else if role == "" {
		return nil, errors.WithStack(port.ErrInvalid)
	}

	var draft *model.Policy

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		existing, err := s.policy(tx, scope, role, model.StatusDraft)
		switch {
		case err == nil:
			draft = existing
		case errors.Is(err, port.ErrNotFound):
			var last int
			err := tx.Model(&model.Policy{}).Where("scope = ? AND role = ?", scope, role).
				Select("COALESCE(MAX(version), 0)").Scan(&last).Error
			if err != nil {
				return err
			}
			draft = &model.Policy{
				ID:      uuid.NewString(),
				Scope:   scope,
				Role:    role,
				Version: last + 1,
				Status:  model.StatusDraft,
			}
		default:
			return err
		}

		draft.Document = doc
		draft.UpdatedAt = now

		return tx.Save(draft).Error
	})
	if err != nil {
		return nil, translate(err)
	}

	return draft, nil
}

func (s *Store) PublishPolicyDraft(ctx context.Context, scope model.PolicyScope, role string, by string, now time.Time) (*model.Policy, error) {
	var draft *model.Policy

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		existing, err := s.policy(tx, scope, role, model.StatusDraft)
		if err != nil {
			return err
		}

		draft = existing
		draft.Status = model.StatusPublished
		draft.PublishedAt = &now
		draft.PublishedBy = by
		draft.UpdatedAt = now

		return tx.Save(draft).Error
	})
	if err != nil {
		return nil, translate(err)
	}

	return draft, nil
}

func (s *Store) DiscardPolicyDraft(ctx context.Context, scope model.PolicyScope, role string) error {
	if scope == model.ScopeInstance {
		role = ""
	}

	result := s.db.WithContext(ctx).Where("scope = ? AND role = ? AND status = ?", scope, role, model.StatusDraft).Delete(&model.Policy{})
	if result.Error != nil {
		return translate(result.Error)
	}

	if result.RowsAffected == 0 {
		return errors.WithStack(port.ErrNotFound)
	}

	return nil
}

func (s *Store) ListPolicyVersions(ctx context.Context, scope model.PolicyScope, role string) ([]model.Policy, error) {
	if scope == model.ScopeInstance {
		role = ""
	}

	var versions []model.Policy
	if err := s.db.WithContext(ctx).Where("scope = ? AND role = ?", scope, role).Order("version DESC").Find(&versions).Error; err != nil {
		return nil, translate(err)
	}

	return versions, nil
}

func (s *Store) ListPolicyDrafts(ctx context.Context) ([]model.Policy, error) {
	var drafts []model.Policy
	if err := s.db.WithContext(ctx).Where("status = ?", model.StatusDraft).Order("scope, role").Find(&drafts).Error; err != nil {
		return nil, translate(err)
	}

	return drafts, nil
}
