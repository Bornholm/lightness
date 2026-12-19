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

	PublishChatCommand(ctx context.Context, command *model.ChatCommand) error
	DeleteChatCommand(ctx context.Context, key string) error
}

// Syncer applies a directory of definitions to the database.
type Syncer struct {
	// Dir is the directory. Empty, there is nothing to synchronize.
	Dir     string
	Store   Store
	Modules *service.ShellModules
	// Extensions installs the packages of the directory. Nil, the
	// directory must hold none.
	Extensions *service.Extensions
	Now        func() time.Time
	// Archives packs the collections the shell mounts for a module.
	Archives CollectionArchives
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
	// A nil pointer in an interface is not a nil interface.
	var extensions ExtensionChecker
	if s.Extensions != nil {
		extensions = s.Extensions
	}

	tree, problems, err := Load(s.Dir, s.Modules, extensions)
	if err == nil && s.Extensions == nil && len(tree.Extensions) > 0 {
		problems = append(problems, ExtensionsDir+" : les extensions ne s'installent pas depuis cette commande")
	}

	return tree, problems, err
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

	before := known{model.DefinitionTemplate: {}, model.DefinitionSkill: {}, model.DefinitionModule: {}, model.DefinitionCollection: {}, model.DefinitionExtension: {}, model.DefinitionCommand: {}}
	for _, entry := range entries {
		// A kind this version does not know is left alone.
		if before[entry.Kind] != nil {
			before[entry.Kind][entry.Key] = entry
		}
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
	legacy := map[model.DefinitionKind]map[string]bool{model.DefinitionTemplate: {}, model.DefinitionSkill: {}, model.DefinitionModule: {}, model.DefinitionCollection: {}, model.DefinitionExtension: {}, model.DefinitionCommand: {}}
	for _, template := range templates {
		legacy[model.DefinitionTemplate][template.Key] = true
	}

	for _, skill := range skills {
		legacy[model.DefinitionSkill][skill.Key] = true
	}

	for _, module := range modules {
		legacy[model.DefinitionModule][module.Name] = true
	}

	// The extensions an administrator disabled: they stay so.
	disabled := map[string]bool{}

	if s.Extensions != nil {
		extensions, err := s.Extensions.List(ctx)
		if err != nil {
			return err
		}

		for _, extension := range extensions {
			legacy[model.DefinitionExtension][extension.ID] = true
			disabled[extension.ID] = extension.Status == model.ExtensionDisabled
		}
	}

	now := outcome.At
	seen := known{model.DefinitionTemplate: {}, model.DefinitionSkill: {}, model.DefinitionModule: {}, model.DefinitionCollection: {}, model.DefinitionExtension: {}, model.DefinitionCommand: {}}

	// record notes a definition of the directory, and returns what to save
	// once it is published: it is new, or its content changed. Nil when
	// there is nothing to publish.
	//
	// A new definition is first saved without a digest, turned off unless
	// it was in use. Its digest is saved by done, after the publication: a
	// publication that fails is tried again at the next synchronization,
	// and what it left behind is not taken for a definition made by hand.
	record := func(kind model.DefinitionKind, key, digest string) (*model.Definition, error) {
		entry, tracked := before[kind][key]
		seen[kind][key] = entry

		if tracked && entry.Digest == digest {
			return nil, nil
		}

		label := string(kind) + " " + key

		if tracked && entry.Digest != "" {
			outcome.Updated = append(outcome.Updated, label)
		} else {
			outcome.Added = append(outcome.Added, label)
		}

		if !tracked {
			entry = model.Definition{Kind: kind, Key: key, Enabled: legacy[kind][key], SyncedAt: now}
			if err := s.Store.SaveDefinition(ctx, &entry); err != nil {
				return nil, errors.WithStack(err)
			}
		}

		entry.Digest, entry.SyncedAt = digest, now

		return &entry, nil
	}

	done := func(entry *model.Definition) error {
		return errors.WithStack(s.Store.SaveDefinition(ctx, entry))
	}

	for _, template := range tree.Templates {
		entry, err := record(model.DefinitionTemplate, template.Key, template.Digest)
		if err != nil {
			return err
		}

		if entry != nil {
			published := &model.WorkspaceTemplate{Key: template.Key, Name: template.Name, Spec: template.Spec, UpdatedAt: now, PublishedAt: &now}
			if err := s.Store.PublishTemplate(ctx, published); err != nil {
				return errors.WithStack(err)
			}

			if err := done(entry); err != nil {
				return err
			}
		}
	}

	for _, skill := range tree.Skills {
		entry, err := record(model.DefinitionSkill, skill.Key, skill.Digest)
		if err != nil {
			return err
		}

		if entry != nil {
			published := &model.Skill{Key: skill.Key, Name: skill.Name, Description: skill.Description, Content: skill.Content, PublishedAt: now}
			if err := s.Store.PublishSkill(ctx, published); err != nil {
				return errors.WithStack(err)
			}

			if err := done(entry); err != nil {
				return err
			}
		}
	}

	for _, module := range tree.Modules {
		entry, err := record(model.DefinitionModule, module.Name, module.Digest)
		if err != nil {
			return err
		}

		if entry == nil {
			continue
		}

		// A new module is installed disabled, and one that is replaced
		// keeps its state: the module itself holds whether it is enabled.
		if _, err := s.Modules.Install(ctx, module.Name, module.Description, module.Code, module.Base, module.Collections); err != nil {
			return errors.WithStack(err)
		}

		if err := done(entry); err != nil {
			return err
		}
	}

	// A collection has nothing to publish: its files are served from the
	// directory. Its entry holds whether it is turned on.
	for _, collection := range tree.Collections {
		entry, err := record(model.DefinitionCollection, collection.Key, collection.Digest)
		if err != nil {
			return err
		}

		if entry != nil {
			if err := done(entry); err != nil {
				return err
			}
		}
	}

	for _, extension := range tree.Extensions {
		entry, err := record(model.DefinitionExtension, extension.ID, extension.Digest)
		if err != nil {
			return err
		}

		if entry == nil {
			continue
		}

		// A version that asks for nothing more keeps its state: the
		// extension itself holds whether it is approved.
		installed, err := s.Extensions.Install(ctx, extension.Archive)
		if err != nil {
			return errors.WithStack(err)
		}

		// Whoever maintains the directory vouches for an extension it
		// enables. One an administrator disabled stays disabled, even
		// when the new version asks for more.
		switch {
		case disabled[extension.ID]:
			if installed.Status != model.ExtensionDisabled {
				err = s.Extensions.Disable(ctx, extension.ID)
			}
		case extension.Enabled && installed.Status == model.ExtensionPending:
			err = s.Extensions.Approve(ctx, extension.ID)
		}

		if err != nil {
			return err
		}

		if err := done(entry); err != nil {
			return err
		}
	}

	for _, command := range tree.Commands {
		entry, err := record(model.DefinitionCommand, command.Key, command.Digest)
		if err != nil {
			return err
		}

		if entry == nil {
			continue
		}

		published := &model.ChatCommand{
			Key: command.Key, Description: command.Description, ArgumentHint: command.ArgumentHint,
			Content: command.Content, PublishedAt: now,
		}
		if err := s.Store.PublishChatCommand(ctx, published); err != nil {
			return errors.WithStack(err)
		}

		if err := done(entry); err != nil {
			return err
		}
	}

	// What left the directory is removed. The workspaces made from a
	// template keep their files, and a conversation keeps what it read.
	for _, entry := range entries {
		if _, still := seen[entry.Kind][entry.Key]; still || seen[entry.Kind] == nil {
			continue
		}

		// Without the service of the extensions, theirs are left as they
		// are: the entry and the extension go together.
		if entry.Kind == model.DefinitionExtension && s.Extensions == nil {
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
		case model.DefinitionExtension:
			err = s.Extensions.Delete(ctx, entry.Key)
		case model.DefinitionCommand:
			err = s.Store.DeleteChatCommand(ctx, entry.Key)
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
