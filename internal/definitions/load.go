// Package definitions reads the workspace templates, the skills and the
// modules of the shell from a directory of the server, and applies them to
// the database.
//
// The directory is meant to be a clone of a git repository: one directory
// per definition, a manifest in YAML and the files beside it.
//
//	templates/<key>/template.yaml   name, description, dependencies, restrictions
//	templates/<key>/files/...       the files a new workspace starts with
//	skills/<key>/SKILL.md           a front matter (name, description), then the skill
//	modules/<name>/module.yaml      description, and the file when there are several
//	modules/<name>/<file>.wasm      the WebAssembly module
//	modules/<name>/<archive>        the base of the module, when module.yaml names one
//	collections/<key>/...           files the extensions read, as they are
//	collections/<key>.yaml          name, description, kind
//	extensions/<id>.zip             a Web extension, and <id>.yaml beside it
//	commands/<name>.md              a command of the conversation
package definitions

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/service"
)

// The names of the directories and of the manifests.
const (
	TemplatesDir     = "templates"
	SkillsDir        = "skills"
	ModulesDir       = "modules"
	TemplateManifest = "template.yaml"
	TemplateFiles    = "files"
	SkillFile        = "SKILL.md"
	ModuleManifest   = "module.yaml"
)

// Bounds of a definition.
const (
	// MaxTemplateBytes bounds the files of one template, together.
	MaxTemplateBytes = 4 << 20
	MaxTemplateFiles = 500
	MaxSkillBytes    = 64 << 10
	MaxDescription   = 600
	// MaxStarters bounds the first messages a template suggests, and
	// MaxStarter the length of each.
	MaxStarters      = 3
	MaxStarter       = 300
	maxManifestBytes = 256 << 10
)

// Key is the form of the key of a template or of a skill: the name of its
// directory.
var Key = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// Template is a workspace template as the directory holds it.
type Template struct {
	Key    string
	Name   string
	Spec   model.TemplateSpec
	Digest string
}

// Skill is a skill as the directory holds it.
type Skill struct {
	Key         string
	Name        string
	Description string
	Content     string
	Digest      string
}

// Module is a module of the shell as the directory holds it.
type Module struct {
	Name        string
	Description string
	Code        []byte
	// Base holds the files the module reads, nil for none.
	Base *service.ModuleBase
	// Collections names the collections the module reads, nil for none.
	Collections *service.ModuleCollections
	Digest      string
}

// Tree is everything a directory defines.
type Tree struct {
	Templates []Template
	Skills    []Skill
	Modules   []Module
	// Collections are described here and served from the directory.
	Collections []Collection
	Extensions  []Extension
	Commands    []Command
}

// ModuleChecker tells whether a module can be installed.
type ModuleChecker interface {
	Check(name, description string, code []byte) error
}

type templateManifest struct {
	Name         string `yaml:"name"`
	Description  string `yaml:"description,omitempty"`
	DefaultModel string `yaml:"default_model,omitempty"`
	Dependencies []struct {
		Kind     string `yaml:"kind"`
		ID       string `yaml:"id"`
		Required bool   `yaml:"required"`
	} `yaml:"dependencies,omitempty"`
	Restrictions map[string][]string `yaml:"restrictions,omitempty"`
	Starters     []string            `yaml:"starters,omitempty"`
}

type skillManifest struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
}

type moduleManifest struct {
	Description string `yaml:"description"`
	File        string `yaml:"file,omitempty"`
	// Base names an archive of the directory and where the shell unpacks
	// it.
	Base *struct {
		Path string `yaml:"path"`
		File string `yaml:"file"`
	} `yaml:"base,omitempty"`
	// Collections names the kind of the collections the module reads, and
	// the directory where the shell mounts them, one per key.
	Collections *struct {
		Kind string `yaml:"kind"`
		Path string `yaml:"path"`
	} `yaml:"collections,omitempty"`
}

// loader reads a directory and collects what is wrong with it.
type loader struct {
	root    string
	modules ModuleChecker
	// extensionChecker is nil when the packages are not to be opened.
	extensionChecker ExtensionChecker
	problems         []string
}

func (l *loader) problem(where, format string, args ...any) {
	l.problems = append(l.problems, where+" : "+fmt.Sprintf(format, args...))
}

// Load reads the definitions of a directory and checks them all. The
// problems name the file and what is wrong with it, for whoever maintains the
// directory. A tree with a problem must not be applied.
func Load(root string, modules ModuleChecker, extensions ExtensionChecker) (*Tree, []string, error) {
	info, err := os.Stat(root)
	if err != nil {
		return nil, nil, err
	}

	if !info.IsDir() {
		return nil, nil, fmt.Errorf("%s is not a directory", root)
	}

	l := &loader{root: root, modules: modules, extensionChecker: extensions}
	tree := &Tree{}

	for _, key := range l.entries(TemplatesDir, Key) {
		if template, ok := l.template(key); ok {
			tree.Templates = append(tree.Templates, template)
		}
	}

	for _, key := range l.entries(SkillsDir, Key) {
		if skill, ok := l.skill(key); ok {
			tree.Skills = append(tree.Skills, skill)
		}
	}

	names := l.entries(ModulesDir, nil)
	if len(names) > model.MaxShellModules {
		l.problem(ModulesDir, "%d modules, le maximum est %d", len(names), model.MaxShellModules)
	}

	for _, name := range names {
		if module, ok := l.module(name); ok {
			tree.Modules = append(tree.Modules, module)
		}
	}

	for _, key := range l.entries(CollectionsDir, Key) {
		if collection, ok := l.collection(key); ok {
			tree.Collections = append(tree.Collections, collection)
		}
	}

	tree.Extensions = l.extensions()
	tree.Commands = l.commands()

	return tree, l.problems, nil
}

// entries lists the directories of a family, sorted. Files beside them, a
// README for one, and hidden entries are left alone.
func (l *loader) entries(family string, form *regexp.Regexp) []string {
	listed, err := os.ReadDir(filepath.Join(l.root, family))
	if os.IsNotExist(err) {
		return nil
	}

	if err != nil {
		l.problem(family, "illisible (%s)", err)

		return nil
	}

	var keys []string

	for _, entry := range listed {
		name := entry.Name()

		switch {
		case strings.HasPrefix(name, "."), !entry.IsDir():
			continue
		case form != nil && !form.MatchString(name):
			l.problem(path.Join(family, name), "le nom du dossier doit être fait de minuscules, de chiffres, de « - » et de « _ », 63 caractères au plus")
		default:
			keys = append(keys, name)
		}
	}

	sort.Strings(keys)

	return keys
}

// read reads a regular file below the root, within a bound. A link is
// refused: a definition holds its own files.
func (l *loader) read(where string, limit int64) ([]byte, bool) {
	full := filepath.Join(l.root, filepath.FromSlash(where))

	info, err := os.Lstat(full)

	switch {
	case os.IsNotExist(err):
		l.problem(where, "fichier absent")

		return nil, false
	case err != nil:
		l.problem(where, "illisible (%s)", err)

		return nil, false
	case !info.Mode().IsRegular():
		l.problem(where, "ce n'est pas un fichier ordinaire")

		return nil, false
	case info.Size() > limit:
		l.problem(where, "le fichier dépasse %d octets", limit)

		return nil, false
	}

	data, err := os.ReadFile(full)
	if err != nil {
		l.problem(where, "illisible (%s)", err)

		return nil, false
	}

	return data, true
}

// manifest decodes a YAML manifest, and refuses a field it does not know:
// a typo in a name must not be a setting silently lost.
func (l *loader) manifest(where string, data []byte, into any) bool {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)

	if err := decoder.Decode(into); err != nil {
		l.problem(where, "YAML invalide (%s)", strings.ReplaceAll(err.Error(), "\n", " "))

		return false
	}

	return true
}

func (l *loader) template(key string) (Template, bool) {
	dir := path.Join(TemplatesDir, key)
	where := path.Join(dir, TemplateManifest)
	before := len(l.problems)

	var manifest templateManifest

	data, ok := l.read(where, maxManifestBytes)
	if !ok || !l.manifest(where, data, &manifest) {
		return Template{}, false
	}

	template := Template{Key: key, Name: strings.TrimSpace(manifest.Name)}
	template.Spec.Description = strings.TrimSpace(manifest.Description)
	template.Spec.DefaultModel = strings.TrimSpace(manifest.DefaultModel)

	if template.Name == "" {
		l.problem(where, "le modèle n'a pas de nom (name)")
	}

	if utf8.RuneCountInString(template.Spec.Description) > MaxDescription {
		l.problem(where, "la description dépasse %d caractères", MaxDescription)
	}

	for _, dependency := range manifest.Dependencies {
		kind := model.ResourceKind(dependency.Kind)
		if kind == model.RetiredKnowledge {
			continue
		}

		// A collection is read by an extension: a template restricts it,
		// and depends on the extension.
		if dependency.ID == "" || !model.ValidResourceKind(kind) || kind == model.ResourceCollection {
			l.problem(where, "dépendance invalide : %s %s", dependency.Kind, dependency.ID)

			continue
		}

		template.Spec.Dependencies = append(template.Spec.Dependencies, model.TemplateDependency{Kind: kind, ID: dependency.ID, Required: dependency.Required})
	}

	for name, ids := range manifest.Restrictions {
		kind := model.ResourceKind(name)
		if kind == model.RetiredKnowledge {
			continue
		}

		if !model.ValidResourceKind(kind) {
			l.problem(where, "famille de restriction inconnue : %s", name)

			continue
		}

		if template.Spec.Restrictions == nil {
			template.Spec.Restrictions = map[model.ResourceKind][]string{}
		}

		// An empty list is a restriction too: it allows nothing.
		template.Spec.Restrictions[kind] = append([]string{}, ids...)
	}

	if len(manifest.Starters) > MaxStarters {
		l.problem(where, "%d questions proposées (starters), le maximum est %d", len(manifest.Starters), MaxStarters)
	}

	for _, starter := range manifest.Starters {
		starter = strings.TrimSpace(starter)

		if starter == "" || utf8.RuneCountInString(starter) > MaxStarter {
			l.problem(where, "une question proposée (starters) est vide ou dépasse %d caractères", MaxStarter)

			continue
		}

		if slices.Contains(template.Spec.Starters, starter) {
			l.problem(where, "une question proposée (starters) est en double")

			continue
		}

		template.Spec.Starters = append(template.Spec.Starters, starter)
	}

	template.Spec.Files = l.templateFiles(path.Join(dir, TemplateFiles))

	if len(l.problems) > before {
		return Template{}, false
	}

	template.Digest = digest(template.Name, template.Spec)

	return template, true
}

// templateFiles reads the files a workspace starts with. They are text: a
// template is reviewed as a diff.
func (l *loader) templateFiles(dir string) []model.TemplateFile {
	root := filepath.Join(l.root, filepath.FromSlash(dir))

	if _, err := os.Stat(root); os.IsNotExist(err) {
		return nil
	}

	var (
		files []model.TemplateFile
		total int64
	)

	err := filepath.WalkDir(root, func(full string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		rel, _ := filepath.Rel(root, full)
		rel = filepath.ToSlash(rel)
		where := path.Join(dir, rel)

		switch {
		case entry.IsDir():
			return nil
		case !entry.Type().IsRegular():
			l.problem(where, "ce n'est pas un fichier ordinaire")

			return nil
		case len(files) >= MaxTemplateFiles:
			l.problem(dir, "plus de %d fichiers", MaxTemplateFiles)

			return filepath.SkipAll
		}

		if _, err := service.NormalizePath(rel); err != nil {
			l.problem(where, "chemin refusé pour un fichier de workspace")

			return nil
		}

		data, ok := l.read(where, MaxTemplateBytes)
		if !ok {
			return nil
		}

		if total += int64(len(data)); total > MaxTemplateBytes {
			l.problem(dir, "les fichiers dépassent %d octets", MaxTemplateBytes)

			return filepath.SkipAll
		}

		if !utf8.Valid(data) {
			l.problem(where, "ce n'est pas un fichier texte en UTF-8")

			return nil
		}

		files = append(files, model.TemplateFile{Path: rel, Content: string(data)})

		return nil
	})
	if err != nil {
		l.problem(dir, "illisible (%s)", err)
	}

	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })

	return files
}

// frontMatter splits a Markdown file into its YAML front matter and what
// follows.
func frontMatter(data []byte) (head, body []byte, ok bool) {
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	if !strings.HasPrefix(text, "---\n") {
		return nil, nil, false
	}

	rest := text[4:]

	end := strings.Index(rest, "\n---\n")
	if end < 0 {
		if !strings.HasSuffix(rest, "\n---") {
			return nil, nil, false
		}

		return []byte(strings.TrimSuffix(rest, "---")), nil, true
	}

	return []byte(rest[:end+1]), []byte(rest[end+5:]), true
}

func (l *loader) skill(key string) (Skill, bool) {
	where := path.Join(SkillsDir, key, SkillFile)
	before := len(l.problems)

	data, ok := l.read(where, MaxSkillBytes+maxManifestBytes)
	if !ok {
		return Skill{}, false
	}

	if !utf8.Valid(data) {
		l.problem(where, "ce n'est pas un fichier texte en UTF-8")

		return Skill{}, false
	}

	head, body, ok := frontMatter(data)
	if !ok {
		l.problem(where, "le fichier doit commencer par un en-tête YAML entre deux lignes « --- », avec name et description")

		return Skill{}, false
	}

	var manifest skillManifest
	if !l.manifest(where, head, &manifest) {
		return Skill{}, false
	}

	skill := Skill{
		Key: key, Name: strings.TrimSpace(manifest.Name), Description: strings.TrimSpace(manifest.Description),
		Content: strings.TrimSpace(string(body)) + "\n",
	}

	switch {
	case skill.Name == "" || skill.Description == "":
		l.problem(where, "un skill a un nom (name) et une description (description)")
	case strings.TrimSpace(skill.Content) == "":
		l.problem(where, "le skill n'a pas de contenu après son en-tête")
	case len(skill.Content) > MaxSkillBytes:
		l.problem(where, "le contenu dépasse %d octets", MaxSkillBytes)
	case utf8.RuneCountInString(skill.Description) > MaxDescription:
		l.problem(where, "la description dépasse %d caractères", MaxDescription)
	}

	if len(l.problems) > before {
		return Skill{}, false
	}

	skill.Digest = digest(skill.Name, skill.Description, skill.Content)

	return skill, true
}

func (l *loader) module(name string) (Module, bool) {
	dir := path.Join(ModulesDir, name)
	where := path.Join(dir, ModuleManifest)

	var manifest moduleManifest

	data, ok := l.read(where, maxManifestBytes)
	if !ok || !l.manifest(where, data, &manifest) {
		return Module{}, false
	}

	file := manifest.File
	if file == "" {
		// Without a name, the only .wasm file of the directory is the module.
		listed, _ := os.ReadDir(filepath.Join(l.root, filepath.FromSlash(dir)))

		var found []string

		for _, entry := range listed {
			if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".wasm") {
				found = append(found, entry.Name())
			}
		}

		if len(found) != 1 {
			l.problem(where, "le dossier contient %d fichiers .wasm : il en faut un seul, ou le champ file", len(found))

			return Module{}, false
		}

		file = found[0]
	}

	if !inDirectory(file) {
		l.problem(where, "file doit nommer un fichier du dossier")

		return Module{}, false
	}

	code, ok := l.read(path.Join(dir, file), model.MaxShellModuleBytes)
	if !ok {
		return Module{}, false
	}

	module := Module{Name: name, Description: strings.TrimSpace(manifest.Description), Code: code}

	if manifest.Base != nil {
		if !inDirectory(manifest.Base.File) {
			l.problem(where, "base.file doit nommer un fichier du dossier")

			return Module{}, false
		}

		archive, ok := l.read(path.Join(dir, manifest.Base.File), model.MaxShellModuleBytes)
		if !ok {
			return Module{}, false
		}

		module.Base = &service.ModuleBase{Path: manifest.Base.Path, Archive: archive}

		if err := service.CheckModuleBase(module.Base); err != nil {
			l.problem(where, "%s", err)

			return Module{}, false
		}
	}

	if manifest.Collections != nil {
		module.Collections = &service.ModuleCollections{Kind: manifest.Collections.Kind, Path: manifest.Collections.Path}

		if err := service.CheckModuleCollections(module.Collections); err != nil {
			l.problem(where, "%s", err)

			return Module{}, false
		}
	}

	if l.modules != nil {
		if err := l.modules.Check(module.Name, module.Description, module.Code); err != nil {
			l.problem(dir, "%s", err)

			return Module{}, false
		}
	}

	sum := sha256.Sum256(code)
	parts := []any{module.Description, hex.EncodeToString(sum[:])}

	// A module without a base keeps the digest it had before bases.
	if module.Base != nil {
		base := sha256.Sum256(module.Base.Archive)
		parts = append(parts, path.Clean(module.Base.Path), hex.EncodeToString(base[:]))
	}

	// Nor does one that reads no collection.
	if module.Collections != nil {
		parts = append(parts, "collections", module.Collections.Kind, path.Clean(module.Collections.Path))
	}

	module.Digest = digest(parts...)

	return module, true
}

// inDirectory reports whether file names a file of the directory itself.
func inDirectory(file string) bool {
	return file != "" && file == path.Base(file) && !strings.HasPrefix(file, ".")
}

// digest names the content of a definition: it changes when the content
// does, and only then.
func digest(parts ...any) string {
	encoded, _ := json.Marshal(parts)
	sum := sha256.Sum256(encoded)

	return hex.EncodeToString(sum[:])
}
