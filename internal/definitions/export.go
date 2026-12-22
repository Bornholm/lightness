package definitions

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/pkg/errors"
	"go.yaml.in/yaml/v3"

	"github.com/bornholm/lightness/internal/core/model"
)

// ExportStore is what an export reads.
type ExportStore interface {
	ListTemplates(ctx context.Context) ([]model.WorkspaceTemplate, error)
	ListSkills(ctx context.Context) ([]model.Skill, error)
	ListShellModules(ctx context.Context) ([]model.ShellModule, error)
	ShellModuleCode(ctx context.Context, name string) ([]byte, error)
	ShellModuleBase(ctx context.Context, name string) ([]byte, error)
}

// Export writes the templates, the skills and the modules of the database as
// a directory of definitions, to start one from an instance that was managed
// by hand. dir must not exist or be empty. It returns how many definitions it
// wrote.
func Export(ctx context.Context, store ExportStore, dir string) (int, error) {
	if listed, err := os.ReadDir(dir); err == nil && len(listed) > 0 {
		return 0, fmt.Errorf("%s is not empty", dir)
	}

	count := 0

	write := func(data []byte, parts ...string) error {
		target := filepath.Join(append([]string{dir}, parts...)...)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return errors.WithStack(err)
		}

		return errors.WithStack(os.WriteFile(target, data, 0o644))
	}

	templates, err := store.ListTemplates(ctx)
	if err != nil {
		return 0, errors.WithStack(err)
	}

	for _, template := range templates {
		manifest := templateManifest{Name: template.Name, Description: template.Spec.Description, DefaultModel: template.Spec.DefaultModel, Starters: template.Spec.Starters}

		for _, dependency := range template.Spec.Dependencies {
			if dependency.Kind == model.RetiredKnowledge {
				continue
			}

			manifest.Dependencies = append(manifest.Dependencies, struct {
				Kind     string `yaml:"kind"`
				ID       string `yaml:"id"`
				Required bool   `yaml:"required"`
			}{string(dependency.Kind), dependency.ID, dependency.Required})
		}

		for kind, ids := range template.Spec.Restrictions {
			// A template saved before 0.20 may still restrict the knowledge
			// bases, or depend on one, which a definition no longer names.
			if kind == model.RetiredKnowledge {
				continue
			}

			if manifest.Restrictions == nil {
				manifest.Restrictions = map[string][]string{}
			}

			manifest.Restrictions[string(kind)] = append([]string{}, ids...)
		}

		encoded, err := yaml.Marshal(manifest)
		if err != nil {
			return 0, errors.WithStack(err)
		}

		if err := write(encoded, TemplatesDir, template.Key, TemplateManifest); err != nil {
			return 0, err
		}

		for _, file := range template.Spec.Files {
			if err := write([]byte(file.Content), TemplatesDir, template.Key, TemplateFiles, filepath.FromSlash(file.Path)); err != nil {
				return 0, err
			}
		}

		count++
	}

	skills, err := store.ListSkills(ctx)
	if err != nil {
		return 0, errors.WithStack(err)
	}

	for _, skill := range skills {
		head, err := yaml.Marshal(skillManifest{Name: skill.Name, Description: skill.Description})
		if err != nil {
			return 0, errors.WithStack(err)
		}

		if err := write([]byte("---\n"+string(head)+"---\n\n"+skill.Content), SkillsDir, skill.Key, SkillFile); err != nil {
			return 0, err
		}

		count++
	}

	modules, err := store.ListShellModules(ctx)
	if err != nil {
		return 0, errors.WithStack(err)
	}

	for _, module := range modules {
		code, err := store.ShellModuleCode(ctx, module.Name)
		if err != nil {
			return 0, errors.WithStack(err)
		}

		manifest := moduleManifest{Description: module.Description}

		if module.BasePath != "" {
			archive, err := store.ShellModuleBase(ctx, module.Name)
			if err != nil {
				return 0, errors.WithStack(err)
			}

			file := "base.tar"
			if bytes.HasPrefix(archive, []byte{0x1f, 0x8b}) {
				file += ".gz"
			}

			manifest.Base = &struct {
				Path string `yaml:"path"`
				File string `yaml:"file"`
			}{Path: module.BasePath, File: file}

			if err := write(archive, ModulesDir, module.Name, file); err != nil {
				return 0, err
			}
		}

		if module.CollectionsKind != "" {
			manifest.Collections = &struct {
				Kind string `yaml:"kind"`
				Path string `yaml:"path"`
			}{Kind: module.CollectionsKind, Path: module.CollectionsPath}
		}

		encoded, err := yaml.Marshal(manifest)
		if err != nil {
			return 0, errors.WithStack(err)
		}

		if err := write(encoded, ModulesDir, module.Name, ModuleManifest); err != nil {
			return 0, err
		}

		if err := write(code, ModulesDir, module.Name, module.Name+".wasm"); err != nil {
			return 0, err
		}

		count++
	}

	return count, nil
}
