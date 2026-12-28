package gorm

import (
	"context"
	"errors"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// lockWorkspace makes the transaction the only one writing to the
// conversation of a workspace until it ends. On PostgreSQL the update takes
// the row lock of the workspace; SQLite has one writer at a time anyway. The
// rules "one open turn" and "one answer per step" are checked by reading,
// and a read alone does not hold under concurrent transactions.
func lockWorkspace(tx *gorm.DB, workspaceID string) error {
	return tx.Model(&model.Workspace{}).Where("id = ?", workspaceID).UpdateColumn("id", workspaceID).Error
}

// nextSeq returns the next sequence number of a workspace's messages. The
// unique index on (workspace_id, seq) turns a race into a failed insert.
func nextSeq(tx *gorm.DB, workspaceID string) (int, error) {
	var last int

	err := tx.Model(&model.Message{}).Where("workspace_id = ?", workspaceID).
		Select("COALESCE(MAX(seq), 0)").Scan(&last).Error

	return last + 1, err
}

func (s *Store) CreateTurn(ctx context.Context, turn *model.Turn, first *model.Message) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockIdle(tx, turn.WorkspaceID); err != nil {
			return err
		}

		return createTurn(tx, turn, first)
	})

	return translate(err)
}

func (s *Store) RewindAndCreateTurn(ctx context.Context, turn *model.Turn, first *model.Message, fromSeq int) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockIdle(tx, turn.WorkspaceID); err != nil {
			return err
		}

		var edited model.Message
		if err := tx.First(&edited, "workspace_id = ? AND seq = ?", turn.WorkspaceID, fromSeq).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return port.ErrInvalid
			}

			return err
		}

		if edited.Role != model.RoleUser || edited.TurnID == "" {
			return port.ErrInvalid
		}

		var from model.Turn
		if err := tx.First(&from, "id = ? AND workspace_id = ?", edited.TurnID, turn.WorkspaceID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return port.ErrInvalid
			}

			return err
		}

		var turns []string
		if err := tx.Model(&model.Turn{}).Where("workspace_id = ? AND number >= ?", turn.WorkspaceID, from.Number).Pluck("id", &turns).Error; err != nil {
			return err
		}

		steps := []*gorm.DB{
			tx.Where("workspace_id = ? AND seq >= ?", turn.WorkspaceID, fromSeq).Delete(&model.Message{}),
			tx.Where("workspace_id = ? AND up_to_seq >= ?", turn.WorkspaceID, fromSeq).Delete(&model.Compaction{}),
			tx.Where("workspace_id = ? AND turn_id IN ?", turn.WorkspaceID, turns).Delete(&model.Interaction{}),
			tx.Where("workspace_id = ? AND turn_id IN ?", turn.WorkspaceID, turns).Delete(&model.Invocation{}),
			tx.Where("workspace_id = ? AND id IN ?", turn.WorkspaceID, turns).Delete(&model.Turn{}),
			// Only the reads: the working directory stays.
			tx.Model(&model.AgentState{}).Where("workspace_id = ?", turn.WorkspaceID).Updates(map[string]any{"reads": "{}", "updated_at": first.CreatedAt}),
		}

		for _, step := range steps {
			if step.Error != nil {
				return step.Error
			}
		}

		return createTurn(tx, turn, first)
	})

	return translate(err)
}

// lockIdle locks the workspace for a write of its conversation, and returns
// ErrConflict when a turn is open.
func lockIdle(tx *gorm.DB, workspaceID string) error {
	if err := lockWorkspace(tx, workspaceID); err != nil {
		return err
	}

	var open int64

	err := tx.Model(&model.Turn{}).
		Where("workspace_id = ? AND status IN ?", workspaceID, []model.TurnStatus{model.TurnRunning, model.TurnWaitingInteraction}).
		Count(&open).Error
	if err != nil {
		return err
	}

	if open > 0 {
		return port.ErrConflict
	}

	return nil
}

// createTurn numbers and writes a turn and its first message.
func createTurn(tx *gorm.DB, turn *model.Turn, first *model.Message) error {
	var last int
	if err := tx.Model(&model.Turn{}).Where("workspace_id = ?", turn.WorkspaceID).
		Select("COALESCE(MAX(number), 0)").Scan(&last).Error; err != nil {
		return err
	}

	turn.Number = last + 1
	if turn.ID == "" {
		turn.ID = uuid.NewString()
	}

	if err := tx.Create(turn).Error; err != nil {
		return err
	}

	seq, err := nextSeq(tx, turn.WorkspaceID)
	if err != nil {
		return err
	}

	first.Seq, first.TurnID, first.WorkspaceID = seq, turn.ID, turn.WorkspaceID
	if first.ID == "" {
		first.ID = uuid.NewString()
	}

	if len(first.Uses) > 0 {
		// The tool of a command runs before the turn opens. A reset made
		// meanwhile does not cover this message, so its uses come after.
		usedAt := first.CreatedAt

		reset, err := lastReset(tx, turn.WorkspaceID)
		if err != nil {
			return err
		}
		if reset != nil && !usedAt.After(reset.CreatedAt) {
			usedAt = reset.CreatedAt.Add(time.Millisecond)
		}
		for i := range first.Uses {
			first.Uses[i].UsedAt = usedAt
		}

		if err := recordUses(tx, first.Uses); err != nil {
			return err
		}
	}

	return tx.Create(first).Error
}

func (s *Store) GetTurn(ctx context.Context, workspaceID, turnID string) (*model.Turn, error) {
	var turn model.Turn
	if err := s.db.WithContext(ctx).First(&turn, "id = ? AND workspace_id = ?", turnID, workspaceID).Error; err != nil {
		return nil, translate(err)
	}

	return &turn, nil
}

func (s *Store) LastTurn(ctx context.Context, workspaceID string) (*model.Turn, error) {
	var turn model.Turn
	if err := s.db.WithContext(ctx).Where("workspace_id = ?", workspaceID).Order("number DESC").First(&turn).Error; err != nil {
		return nil, translate(err)
	}

	return &turn, nil
}

func (s *Store) MoveTurn(ctx context.Context, turnID string, from []model.TurnStatus, to model.TurnStatus, reason string, now time.Time) error {
	updates := map[string]any{"status": to, "error": reason}
	if !to.Open() {
		updates["ended_at"] = now
	}

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var turn model.Turn
		if err := tx.Select("workspace_id").First(&turn, "id = ?", turnID).Error; err != nil {
			return err
		}

		// A turn closes under the same lock a step answers under: a
		// stop either lands before the answer, which is then refused,
		// or after it, and then sees its calls.
		if err := lockWorkspace(tx, turn.WorkspaceID); err != nil {
			return err
		}

		result := tx.Model(&model.Turn{}).Where("id = ? AND status IN ?", turnID, from).Updates(updates)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return port.ErrConflict
		}

		return nil
	})

	return translate(err)
}

func (s *Store) SetTurnHolder(ctx context.Context, turnID, holder string) error {
	return translate(s.db.WithContext(ctx).Model(&model.Turn{}).Where("id = ?", turnID).Update("holder", holder).Error)
}

func (s *Store) SetTurnCompaction(ctx context.Context, turnID, compactionID string) error {
	return translate(s.db.WithContext(ctx).Model(&model.Turn{}).Where("id = ?", turnID).Update("compaction_id", compactionID).Error)
}

func (s *Store) AppendMessage(ctx context.Context, message *model.Message) error {
	if message.ID == "" {
		message.ID = uuid.NewString()
	}

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockWorkspace(tx, message.WorkspaceID); err != nil {
			return err
		}

		var existing int64
		if err := tx.Model(&model.Message{}).Where("id = ?", message.ID).Count(&existing).Error; err != nil {
			return err
		}
		if existing > 0 {
			return port.ErrConflict
		}

		seq, err := nextSeq(tx, message.WorkspaceID)
		if err != nil {
			return err
		}

		message.Seq = seq

		return tx.Create(message).Error
	})

	return translate(err)
}

func (s *Store) AppendAnswer(ctx context.Context, message *model.Message, afterSeq int, interactions []*model.Interaction) error {
	if message.ID == "" {
		message.ID = uuid.NewString()
	}

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockWorkspace(tx, message.WorkspaceID); err != nil {
			return err
		}

		var running int64
		if err := tx.Model(&model.Turn{}).Where("id = ? AND status = ?", message.TurnID, model.TurnRunning).Count(&running).Error; err != nil {
			return err
		}

		seq, err := nextSeq(tx, message.WorkspaceID)
		if err != nil {
			return err
		}

		if running == 0 || seq != afterSeq+1 {
			return port.ErrConflict
		}

		message.Seq = seq

		if err := tx.Create(message).Error; err != nil {
			return err
		}

		waits := false

		for _, interaction := range interactions {
			if err := tx.Create(interaction).Error; err != nil {
				return err
			}

			waits = waits || (interaction.Blocking && interaction.Status == model.InteractionPending)
		}

		if !waits {
			return nil
		}

		return tx.Model(&model.Turn{}).Where("id = ?", message.TurnID).Update("status", model.TurnWaitingInteraction).Error
	})

	return translate(err)
}

func (s *Store) GetInteraction(ctx context.Context, workspaceID, id string) (*model.Interaction, error) {
	var interaction model.Interaction
	if err := s.db.WithContext(ctx).First(&interaction, "workspace_id = ? AND id = ?", workspaceID, id).Error; err != nil {
		return nil, translate(err)
	}

	return &interaction, nil
}

func (s *Store) ListInteractions(ctx context.Context, workspaceID string) ([]model.Interaction, error) {
	var interactions []model.Interaction
	if err := s.db.WithContext(ctx).Where("workspace_id = ?", workspaceID).Order("created_at, id").Find(&interactions).Error; err != nil {
		return nil, translate(err)
	}

	return interactions, nil
}

func (s *Store) CloseInteraction(ctx context.Context, interaction *model.Interaction, result *model.Message, holder string) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockWorkspace(tx, interaction.WorkspaceID); err != nil {
			return err
		}

		// The move from pending is what makes an answer count once:
		// whoever comes second changes no row and records nothing.
		moved := tx.Model(&model.Interaction{}).
			Where("id = ? AND status = ?", interaction.ID, model.InteractionPending).
			Updates(map[string]any{"status": interaction.Status, "response": interaction.Response, "closed_at": interaction.ClosedAt})
		if moved.Error != nil {
			return moved.Error
		}

		if moved.RowsAffected == 0 {
			return port.ErrConflict
		}

		seq, err := nextSeq(tx, result.WorkspaceID)
		if err != nil {
			return err
		}

		result.Seq = seq

		if err := tx.Create(result).Error; err != nil {
			return err
		}

		var awaited int64

		err = tx.Model(&model.Interaction{}).
			Where("turn_id = ? AND status = ? AND blocking = ?", interaction.TurnID, model.InteractionPending, true).
			Count(&awaited).Error
		if err != nil || awaited > 0 {
			return err
		}

		return tx.Model(&model.Turn{}).
			Where("id = ? AND status = ?", interaction.TurnID, model.TurnWaitingInteraction).
			Updates(map[string]any{"status": model.TurnRunning, "holder": holder}).Error
	})

	return translate(err)
}

func (s *Store) CancelInteractions(ctx context.Context, turnID string, now time.Time) error {
	err := s.db.WithContext(ctx).Model(&model.Interaction{}).
		Where("turn_id = ? AND status = ?", turnID, model.InteractionPending).
		Updates(map[string]any{"status": model.InteractionCancelled, "closed_at": now}).Error

	return translate(err)
}

func (s *Store) BeginInvocation(ctx context.Context, invocation *model.Invocation) error {
	return translate(s.db.WithContext(ctx).Create(invocation).Error)
}

func (s *Store) GetInvocation(ctx context.Context, id string) (*model.Invocation, error) {
	var invocation model.Invocation
	if err := s.db.WithContext(ctx).First(&invocation, "id = ?", id).Error; err != nil {
		return nil, translate(err)
	}

	return &invocation, nil
}

func (s *Store) GetMessage(ctx context.Context, id string) (*model.Message, error) {
	var message model.Message
	if err := s.db.WithContext(ctx).First(&message, "id = ?", id).Error; err != nil {
		return nil, translate(err)
	}

	return &message, nil
}

func (s *Store) ListMessages(ctx context.Context, workspaceID string, afterSeq int) ([]model.Message, error) {
	var messages []model.Message

	err := s.db.WithContext(ctx).Where("workspace_id = ? AND seq > ?", workspaceID, afterSeq).Order("seq").Find(&messages).Error
	if err != nil {
		return nil, translate(err)
	}

	return messages, nil
}

func (s *Store) SaveCompaction(ctx context.Context, compaction *model.Compaction) error {
	if compaction.ID == "" {
		compaction.ID = uuid.NewString()
	}

	return translate(s.db.WithContext(ctx).Create(compaction).Error)
}

func (s *Store) LatestCompaction(ctx context.Context, workspaceID string) (*model.Compaction, error) {
	var compaction model.Compaction

	err := s.db.WithContext(ctx).Where("workspace_id = ?", workspaceID).Order("up_to_seq DESC, created_at DESC").First(&compaction).Error
	if err != nil {
		return nil, translate(err)
	}

	return &compaction, nil
}

func (s *Store) SaveCommandCompaction(ctx context.Context, compaction *model.Compaction) error {
	if compaction.ID == "" {
		compaction.ID = uuid.NewString()
	}

	compaction.Command = true

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockWorkspace(tx, compaction.WorkspaceID); err != nil {
			return err
		}

		var open int64

		err := tx.Model(&model.Turn{}).
			Where("workspace_id = ? AND status IN ?", compaction.WorkspaceID, []model.TurnStatus{model.TurnRunning, model.TurnWaitingInteraction}).
			Count(&open).Error
		if err != nil {
			return err
		}

		if open > 0 {
			return port.ErrConflict
		}

		if compaction.Strategy == model.CompactionReset {
			last, err := nextSeq(tx, compaction.WorkspaceID)
			if err != nil {
				return err
			}

			compaction.UpToSeq = last - 1

			// Only the reads: the working directory stays.
			err = tx.Model(&model.AgentState{}).Where("workspace_id = ?", compaction.WorkspaceID).
				Updates(map[string]any{"reads": "{}", "updated_at": compaction.CreatedAt}).Error
			if err != nil {
				return err
			}
		}

		return tx.Create(compaction).Error
	})

	return translate(err)
}

func (s *Store) ListCommandCompactions(ctx context.Context, workspaceID string) ([]model.Compaction, error) {
	var compactions []model.Compaction

	err := s.db.WithContext(ctx).Where("workspace_id = ? AND command = ?", workspaceID, true).Order("created_at").Find(&compactions).Error
	if err != nil {
		return nil, translate(err)
	}

	return compactions, nil
}

func (s *Store) GetAgentState(ctx context.Context, workspaceID string) (*model.AgentState, error) {
	state := model.AgentState{WorkspaceID: workspaceID}

	err := s.db.WithContext(ctx).Where("workspace_id = ?", workspaceID).Limit(1).Find(&state).Error
	if err != nil {
		return nil, translate(err)
	}

	if state.Reads == nil {
		state.Reads = map[string]string{}
	}

	return &state, nil
}

func (s *Store) SaveAgentState(ctx context.Context, state *model.AgentState) error {
	return translate(s.db.WithContext(ctx).Save(state).Error)
}

func (s *Store) DeleteConversation(ctx context.Context, workspaceID string) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, table := range []any{&model.Message{}, &model.ObjectUse{}, &model.Turn{}, &model.Compaction{}, &model.AgentState{}, &model.Interaction{}, &model.Invocation{}} {
			if err := tx.Where("workspace_id = ?", workspaceID).Delete(table).Error; err != nil {
				return err
			}
		}

		return nil
	})

	return translate(err)
}

func (s *Store) ListSkills(ctx context.Context) ([]model.Skill, error) {
	var all []model.Skill
	if err := s.db.WithContext(ctx).Order("key, version DESC").Find(&all).Error; err != nil {
		return nil, translate(err)
	}

	seen := map[string]bool{}
	latest := make([]model.Skill, 0, len(all))

	for _, skill := range all {
		if !seen[skill.Key] {
			seen[skill.Key] = true
			latest = append(latest, skill)
		}
	}

	return latest, nil
}

func (s *Store) GetSkill(ctx context.Context, key string, version int) (*model.Skill, error) {
	var skill model.Skill
	if err := s.db.WithContext(ctx).First(&skill, "key = ? AND version = ?", key, version).Error; err != nil {
		return nil, translate(err)
	}

	return &skill, nil
}

func (s *Store) PublishSkill(ctx context.Context, skill *model.Skill) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var last int
		if err := tx.Model(&model.Skill{}).Where("key = ?", skill.Key).Select("COALESCE(MAX(version), 0)").Scan(&last).Error; err != nil {
			return err
		}

		skill.Version = last + 1

		return tx.Create(skill).Error
	})

	return translate(err)
}

func (s *Store) DeleteSkill(ctx context.Context, key string) error {
	return translate(s.db.WithContext(ctx).Delete(&model.Skill{}, "key = ?", key).Error)
}

func (s *Store) ListChatCommands(ctx context.Context) ([]model.ChatCommand, error) {
	var commands []model.ChatCommand
	if err := s.db.WithContext(ctx).Order("key").Find(&commands).Error; err != nil {
		return nil, translate(err)
	}

	return commands, nil
}

func (s *Store) PublishChatCommand(ctx context.Context, command *model.ChatCommand) error {
	return translate(s.db.WithContext(ctx).Save(command).Error)
}

func (s *Store) DeleteChatCommand(ctx context.Context, key string) error {
	return translate(s.db.WithContext(ctx).Delete(&model.ChatCommand{}, "key = ?", key).Error)
}

var _ port.ConversationStore = &Store{}

func (s *Store) GetMessageAt(ctx context.Context, workspaceID string, seq int) (*model.Message, error) {
	var message model.Message
	if err := s.db.WithContext(ctx).First(&message, "workspace_id = ? AND seq = ?", workspaceID, seq).Error; err != nil {
		return nil, translate(err)
	}

	return &message, nil
}
