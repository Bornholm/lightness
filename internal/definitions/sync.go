package definitions

import (
	"context"
	"time"

	"github.com/pkg/errors"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
)

// Store is what a synchronization reads and writes.
type Store interface {
	port.DefinitionStore

	ListTemplates(ctx context.Context) ([]model.WorkspaceTemplate, error)
	PublishTemplate(ctx context.Context, template *model.WorkspaceTemplate) error
	DeleteTemplate(ctx context.Context, key string) error

	ListSkills(ctx context.Context) ([]model.Skill, error)
	PublishSkill(ctx context.Context, skill *model.Skill) error
	DeleteSkill(ctx context.Context, key string) error
}

// Syncer applies a directory of definitions to the database.
type Syncer struct {
	// Dir is the directory. Empty, there is nothing to synchronize.
	Dir     string
	Store   Store
	Modules *service.ShellModules
	Now     func() time.Time
}

func (s *Syncer) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}

	return time.Now()
}

// Configured tells whether a directory of definitions is set.
func (s *Syncer) Configured() bool {
	return s != nil && s.Dir != ""
}

// Check reads the directory and returns what is wrong with it, without
// changing anything.
func (s *Syncer) Check() (*Tree, []string, error) {
	return Load(s.Dir, s.Modules)
}

// Sync reads the directory and applies it: a definition that is new or that
// changed is published as a new version, and one that left the directory is
// removed. Nothing is applied when a definition is wrong. The outcome is
// recorded, and returned.
//
// A new definition arrives turned off, for an administrator to turn on. One
// that replaces a definition made before the directory existed keeps it in
// use.
func (s *Syncer) Sync(ctx context.Context) (*model.DefinitionSync, error) {
	outcome := &model.DefinitionSync{At: s.now()}

	tree, problems, err := s.Check()

	switch {
	case err != nil:
		outcome.Problems = []string{"Le dossier des définitions est illisible : " + err.Error()}
	case len(problems) > 0:
		outcome.Problems = problems
	default:
		if err := s.apply(ctx, tree, outcome); err != nil {
			return nil, err
		}

		outcome.OK = true
	}

	if err := s.Store.SaveDefinitionSync(ctx, outcome); err != nil {
		return nil, errors.WithStack(err)
	}

	return outcome, nil
}

// known indexes the definitions that came from the directory.
type known map[model.DefinitionKind]map[string]model.Definition

func (s *Syncer) apply(ctx context.Context, tree *Tree, outcome *model.DefinitionSync) error {
	entries, err := s.Store.ListDefinitions(ctx)
	if err != nil {
		return errors.WithStack(err)
	}

	before := known{model.DefinitionTemplate: {}, model.DefinitionSkill: {}, model.DefinitionModule: {}}
	for _, entry := range entries {
		before[entry.Kind][entry.Key] = entry
	}

	templates, err := s.Store.ListTemplates(ctx)
	if err != nil {
		return errors.WithStack(err)
	}

	skills, err := s.Store.ListSkills(ctx)
	if err != nil {
		return errors.WithStack(err)
	}

	modules, err := s.Modules.List(ctx)
	if err != nil {
		return errors.WithStack(err)
	}

	// What exists without coming from the directory was made by hand
	// before: a definition of the same key takes it over, still in use.
	legacy := map[model.DefinitionKind]map[string]bool{model.DefinitionTemplate: {}, model.DefinitionSkill: {}, model.DefinitionModule: {}}
	for _, template := range templates {
		legacy[model.DefinitionTemplate][template.Key] = true
	}

	for _, skill := range skills {
		legacy[model.DefinitionSkill][skill.Key] = true
	}

	for _, module := range modules {
		legacy[model.DefinitionModule][module.Name] = true
	}

	now := outcome.At
	seen := known{model.DefinitionTemplate: {}, model.DefinitionSkill: {}, model.DefinitionModule: {}}

	// record notes a definition of the directory, and tells whether it has
	// to be published: it is new, or its content changed.
	record := func(kind model.DefinitionKind, key, digest string) (publish, fresh bool, err error) {
		entry, tracked := before[kind][key]
		seen[kind][key] = entry

		if tracked && entry.Digest == digest {
			return false, false, nil
		}

		label := string(kind) + " " + key

		if tracked {
			outcome.Updated = append(outcome.Updated, label)
		} else {
			outcome.Added = append(outcome.Added, label)
			// Turned off until someone turns it on, unless it was in use.
			entry = model.Definition{Kind: kind, Key: key, Enabled: legacy[kind][key]}
		}

		entry.Digest, entry.SyncedAt = digest, now

		return true, !tracked && !legacy[kind][key], errors.WithStack(s.Store.SaveDefinition(ctx, &entry))
	}

	for _, template := range tree.Templates {
		publish, _, err := record(model.DefinitionTemplate, template.Key, template.Digest)
		if err != nil {
			return err
		}

		if publish {
			published := &model.WorkspaceTemplate{Key: template.Key, Name: template.Name, Spec: template.Spec, UpdatedAt: now, PublishedAt: &now}
			if err := s.Store.PublishTemplate(ctx, published); err != nil {
				return errors.WithStack(err)
			}
		}
	}

	for _, skill := range tree.Skills {
		publish, _, err := record(model.DefinitionSkill, skill.Key, skill.Digest)
		if err != nil {
			return err
		}

		if publish {
			published := &model.Skill{Key: skill.Key, Name: skill.Name, Description: skill.Description, Content: skill.Content, PublishedAt: now}
			if err := s.Store.PublishSkill(ctx, published); err != nil {
				return errors.WithStack(err)
			}
		}
	}

	for _, module := range tree.Modules {
		publish, fresh, err := record(model.DefinitionModule, module.Name, module.Digest)
		if err != nil {
			return err
		}

		if !publish {
			continue
		}

		if _, err := s.Modules.Install(ctx, module.Name, module.Description, module.Code); err != nil {
			return errors.WithStack(err)
		}

		// A module is code that runs in the browser of the users: a new
		// one waits for an administrator. The module itself holds whether
		// it is enabled.
		if fresh {
			if err := s.Modules.SetEnabled(ctx, module.Name, false); err != nil {
				return errors.WithStack(err)
			}
		}
	}

	// What left the directory is removed. The workspaces made from a
	// template keep their files, and a conversation keeps what it read.
	for _, entry := range entries {
		if _, still := seen[entry.Kind][entry.Key]; still {
			continue
		}

		var err error

		switch entry.Kind {
		case model.DefinitionTemplate:
			err = s.Store.DeleteTemplate(ctx, entry.Key)
		case model.DefinitionSkill:
			err = s.Store.DeleteSkill(ctx, entry.Key)
		case model.DefinitionModule:
			err = s.Modules.Delete(ctx, entry.Key)
		}

		if err != nil && !errors.Is(err, port.ErrNotFound) {
			return errors.WithStack(err)
		}

		if err := s.Store.DeleteDefinition(ctx, entry.Kind, entry.Key); err != nil {
			return errors.WithStack(err)
		}

		outcome.Removed = append(outcome.Removed, string(entry.Kind)+" "+entry.Key)
	}

	return nil
}
