package definitions_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	gormstore "github.com/bornholm/lightness/internal/adapter/gorm"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/internal/definitions"
	"github.com/bornholm/lightness/internal/sandbox"
)

// tinyModule is the smallest program WASI runs: it exports _start and a
// memory.
var tinyModule = []byte{
	0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00,
	0x01, 0x04, 0x01, 0x60, 0x00, 0x00,
	0x03, 0x02, 0x01, 0x00,
	0x05, 0x03, 0x01, 0x00, 0x01,
	0x07, 0x13, 0x02, 0x06, 'm', 'e', 'm', 'o', 'r', 'y', 0x02, 0x00, 0x06, '_', 's', 't', 'a', 'r', 't', 0x00, 0x00,
	0x0a, 0x04, 0x01, 0x02, 0x00, 0x0b,
}

func write(t *testing.T, root, name, content string) {
	t.Helper()

	full := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("%+v", err)
	}

	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatalf("%+v", err)
	}
}

func setup(t *testing.T) (*definitions.Syncer, *gormstore.Store, string) {
	t.Helper()

	store, err := gormstore.Open(filepath.Join(t.TempDir(), "base.sqlite"))
	if err != nil {
		t.Fatalf("%+v", err)
	}

	t.Cleanup(func() { _ = store.Close() })

	dir := t.TempDir()

	return &definitions.Syncer{Dir: dir, Store: store, Modules: &service.ShellModules{Store: store, CommandTaken: sandbox.CommandTaken}}, store, dir
}

func tree(t *testing.T, dir string) {
	t.Helper()

	write(t, dir, "README.md", "# Définitions\n")
	write(t, dir, "templates/csv/template.yaml", `
name: Analyse CSV
description: Pour explorer des fichiers CSV.
dependencies:
  - kind: tool
    id: shell_exec
    required: true
restrictions:
  shell_command: [cat, ls]
`)
	write(t, dir, "templates/csv/files/AGENTS.md", "# Consignes\n")
	write(t, dir, "templates/csv/files/data/exemple.csv", "a,b\n1,2\n")
	write(t, dir, "skills/charte/SKILL.md", "---\nname: Charte\ndescription: La charte de rédaction.\n---\n\n# Charte\n\nÉcrire court.\n")
	write(t, dir, "modules/outil/module.yaml", "description: Un outil\nbase:\n  path: /opt/outil\n  file: lib.tar.gz\ncollections:\n  kind: outil\n  path: /usr/share/outil\n")
	write(t, dir, "modules/outil/lib.tar.gz", string(baseArchive()))
	write(t, dir, "modules/outil/outil.wasm", string(tinyModule))
}

// A template written for 0.19 may restrict the knowledge bases, or depend
// on one. The family is gone: the template loads without it, and the rest
// of the directory still applies.
func TestSync_RetiredKnowledgeFamily(t *testing.T) {
	syncer, store, dir := setup(t)
	ctx := t.Context()

	write(t, dir, "templates/docs/template.yaml", `
name: Documentation
dependencies:
  - kind: knowledge
    id: kb-1
restrictions:
  knowledge: [kb-1]
  shell_command: [cat]
`)

	outcome, err := syncer.Sync(ctx)
	if err != nil || !outcome.OK {
		t.Fatalf("sync: %+v, %+v", outcome, err)
	}

	template, err := store.PublishedTemplate(ctx, "docs")
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if len(template.Spec.Dependencies) != 0 || len(template.Spec.Restrictions) != 1 ||
		!slices.Equal(template.Spec.Restrictions[model.ResourceShellCommand], []string{"cat"}) {
		t.Errorf("template: %+v", template.Spec)
	}
}

// A directory is applied as a whole: every definition becomes a version in
// the database, turned off until an administrator turns it on. Applying it
// again changes nothing, a change publishes a new version, and what leaves
// the directory is removed.
func TestSync(t *testing.T) {
	syncer, store, dir := setup(t)
	ctx := t.Context()

	tree(t, dir)

	outcome, err := syncer.Sync(ctx)
	if err != nil || !outcome.OK {
		t.Fatalf("sync: %+v, %+v", outcome, err)
	}

	if want := []string{"template csv", "skill charte", "module outil"}; !slices.Equal(outcome.Added, want) {
		t.Errorf("added %v, wanted %v", outcome.Added, want)
	}

	template, err := store.PublishedTemplate(ctx, "csv")
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if template.Name != "Analyse CSV" || template.Version != 1 || len(template.Spec.Files) != 2 ||
		template.Spec.Files[1].Path != "data/exemple.csv" || template.Spec.Files[1].Content != "a,b\n1,2\n" ||
		!template.Spec.Dependencies[0].Required || !slices.Equal(template.Spec.Restrictions[model.ResourceShellCommand], []string{"cat", "ls"}) {
		t.Errorf("template: %+v", template)
	}

	skills, _ := store.ListSkills(ctx)
	if len(skills) != 1 || skills[0].Name != "Charte" || skills[0].Content != "# Charte\n\nÉcrire court.\n" {
		t.Errorf("skills: %+v", skills)
	}

	modules, _ := store.ListShellModules(ctx)
	if len(modules) != 1 || modules[0].Name != "outil" || modules[0].Enabled {
		t.Errorf("modules: a new module must arrive disabled: %+v", modules)
	}

	if modules[0].CollectionsKind != "outil" || modules[0].CollectionsPath != "/usr/share/outil" {
		t.Errorf("modules: the collections the module reads were not kept: %+v", modules[0])
	}

	for _, kind := range []model.DefinitionKind{model.DefinitionTemplate, model.DefinitionSkill} {
		if disabled, _ := store.DefinitionsDisabled(ctx, kind); len(disabled) != 1 {
			t.Errorf("%s: a new definition must arrive turned off: %v", kind, disabled)
		}
	}

	// The same directory again: nothing to publish.
	outcome, err = syncer.Sync(ctx)
	if err != nil || !outcome.OK || len(outcome.Added)+len(outcome.Updated)+len(outcome.Removed) != 0 {
		t.Fatalf("a second sync changed something: %+v, %+v", outcome, err)
	}

	// A change publishes a new version and keeps what the administrator chose.
	if err := store.SetDefinitionEnabled(ctx, model.DefinitionTemplate, "csv", true); err != nil {
		t.Fatalf("%+v", err)
	}

	write(t, dir, "templates/csv/files/AGENTS.md", "# Consignes\n\nRépondre en français.\n")

	outcome, err = syncer.Sync(ctx)
	if err != nil || !slices.Equal(outcome.Updated, []string{"template csv"}) || len(outcome.Added) != 0 {
		t.Fatalf("after a change: %+v, %+v", outcome, err)
	}

	if template, _ := store.PublishedTemplate(ctx, "csv"); template.Version != 2 || !strings.Contains(template.Spec.Files[0].Content, "français") {
		t.Errorf("the change was not published as version 2: %+v", template)
	}

	if disabled, _ := store.DefinitionsDisabled(ctx, model.DefinitionTemplate); disabled["csv"] {
		t.Errorf("a change turned the template off again")
	}

	// A definition that is wrong stops everything: nothing is applied.
	write(t, dir, "skills/charte/SKILL.md", "---\nname: Charte v2\ndescription: Autre.\n---\n\nNouveau.\n")
	write(t, dir, "templates/cassé/template.yaml", "name: x\n")
	write(t, dir, "templates/vide/template.yaml", "nom: faute de frappe\n")
	write(t, dir, "templates/sorti/template.yaml", "name: Sorti\n")
	write(t, dir, "templates/sorti/files/binaire.bin", "\xff\xfe")
	write(t, dir, "modules/faux/module.yaml", "description: Pas un module\n")
	write(t, dir, "modules/faux/faux.wasm", "pas un module")
	write(t, dir, "modules/ls/module.yaml", "description: Nom pris\n")
	write(t, dir, "modules/ls/ls.wasm", string(tinyModule))
	write(t, dir, "modules/lecteur/module.yaml", "description: Lit l'espace de travail\ncollections:\n  kind: amatl\n  path: /home/user\n")
	write(t, dir, "modules/lecteur/lecteur.wasm", string(tinyModule))

	outcome, err = syncer.Sync(ctx)
	if err != nil || outcome.OK {
		t.Fatalf("a wrong directory was applied: %+v, %+v", outcome, err)
	}

	problems := strings.Join(outcome.Problems, "\n")
	for _, want := range []string{"templates/cassé", "templates/vide/template.yaml", "templates/sorti/files/binaire.bin", "modules/faux", "modules/ls", "modules/lecteur"} {
		if !strings.Contains(problems, want) {
			t.Errorf("no problem reported for %s in:\n%s", want, problems)
		}
	}

	if skills, _ := store.ListSkills(ctx); skills[0].Name != "Charte" {
		t.Errorf("a wrong directory changed a skill: %+v", skills)
	}

	if last, err := store.LastDefinitionSync(ctx); err != nil || last.OK || len(last.Problems) == 0 {
		t.Errorf("the failed sync was not recorded: %+v, %+v", last, err)
	}

	// What leaves the directory is removed; what was made by hand stays.
	for _, gone := range []string{"templates/cassé", "templates/vide", "templates/sorti", "modules/faux", "modules/ls", "modules/lecteur", "modules/outil", "skills/charte"} {
		if err := os.RemoveAll(filepath.Join(dir, filepath.FromSlash(gone))); err != nil {
			t.Fatalf("%+v", err)
		}
	}

	if err := store.PublishSkill(ctx, &model.Skill{Key: "ancien", Name: "Ancien", Description: "Fait à la main", Content: "x"}); err != nil {
		t.Fatalf("%+v", err)
	}

	outcome, err = syncer.Sync(ctx)
	if err != nil || !outcome.OK || !slices.Equal(outcome.Removed, []string{"module outil", "skill charte"}) {
		t.Fatalf("after removals: %+v, %+v", outcome, err)
	}

	if skills, _ := store.ListSkills(ctx); len(skills) != 1 || skills[0].Key != "ancien" {
		t.Errorf("skills after removals: %+v", skills)
	}

	if modules, _ := store.ListShellModules(ctx); len(modules) != 0 {
		t.Errorf("modules after removals: %+v", modules)
	}

	// A definition of the directory takes over one made by hand, in use.
	write(t, dir, "skills/ancien/SKILL.md", "---\nname: Ancien\ndescription: Repris par le dossier\n---\n\ny\n")

	if outcome, err = syncer.Sync(ctx); err != nil || !outcome.OK {
		t.Fatalf("taking over: %+v, %+v", outcome, err)
	}

	if disabled, _ := store.DefinitionsDisabled(ctx, model.DefinitionSkill); disabled["ancien"] {
		t.Errorf("a skill that was in use came back turned off")
	}

	if skills, _ := store.ListSkills(ctx); len(skills) != 1 || skills[0].Version != 2 || skills[0].Description != "Repris par le dossier" {
		t.Errorf("skills after taking over: %+v", skills)
	}
}

// What an instance holds is written as a directory that reads back the same.
func TestExport(t *testing.T) {
	syncer, store, dir := setup(t)
	ctx := t.Context()

	tree(t, dir)

	if outcome, err := syncer.Sync(ctx); err != nil || !outcome.OK {
		t.Fatalf("sync: %+v, %+v", outcome, err)
	}

	want, problems, err := definitions.Load(dir, syncer.Modules, nil)
	if err != nil || len(problems) != 0 {
		t.Fatalf("load: %v, %+v", problems, err)
	}

	out := filepath.Join(t.TempDir(), "export")

	count, err := definitions.Export(ctx, store, out)
	if err != nil || count != 3 {
		t.Fatalf("export: %d, %+v", count, err)
	}

	got, problems, err := definitions.Load(out, syncer.Modules, nil)
	if err != nil || len(problems) != 0 {
		t.Fatalf("load of the export: %v, %+v", problems, err)
	}

	if got.Templates[0].Digest != want.Templates[0].Digest || got.Skills[0].Digest != want.Skills[0].Digest || got.Modules[0].Digest != want.Modules[0].Digest {
		t.Errorf("the export does not read back the same:\n%+v\n%+v", got, want)
	}

	if base := got.Modules[0].Base; base == nil || base.Path != "/opt/outil" {
		t.Errorf("the export lost the base of the module: %+v", base)
	}

	if collections := got.Modules[0].Collections; collections == nil || collections.Kind != "outil" || collections.Path != "/usr/share/outil" {
		t.Errorf("the export lost the collections of the module: %+v", collections)
	}

	if _, err := definitions.Export(ctx, store, out); err == nil {
		t.Errorf("an export into a directory that is not empty was accepted")
	}
}

// A template published by 0.19 may still name the knowledge family. The
// export leaves it out, so the directory it writes loads back clean.
func TestExport_RetiredKnowledgeFamily(t *testing.T) {
	_, store, _ := setup(t)
	ctx := t.Context()

	template := &model.WorkspaceTemplate{Key: "docs", Name: "Docs", Spec: model.TemplateSpec{
		Files:        []model.TemplateFile{{Path: "AGENTS.md", Content: "# Docs\n"}},
		Dependencies: []model.TemplateDependency{{Kind: model.RetiredKnowledge, ID: "kb-1", Required: true}},
		Restrictions: map[model.ResourceKind][]string{model.RetiredKnowledge: {"kb-1"}, model.ResourceShellCommand: {"cat"}},
	}}
	if err := store.PublishTemplate(ctx, template); err != nil {
		t.Fatalf("%+v", err)
	}

	out := filepath.Join(t.TempDir(), "export")
	if _, err := definitions.Export(ctx, store, out); err != nil {
		t.Fatalf("%+v", err)
	}

	raw, err := os.ReadFile(filepath.Join(out, "templates", "docs", "template.yaml"))
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if strings.Contains(string(raw), "knowledge") || !strings.Contains(string(raw), "shell_command") {
		t.Errorf("manifest:\n%s", raw)
	}
}

// flaky fails the publication of the skills while broken is set.
type flaky struct {
	*gormstore.Store

	broken bool
}

func (f *flaky) PublishSkill(ctx context.Context, skill *model.Skill) error {
	if f.broken {
		return errors.New("the database is away")
	}

	return f.Store.PublishSkill(ctx, skill)
}

// A publication that fails is tried again at the next synchronization, and
// what it publishes then is still turned off. A skill that is turned off is
// loaded neither by its key nor by a version.
func TestSync_FailedPublication(t *testing.T) {
	syncer, store, dir := setup(t)
	ctx := t.Context()

	tree(t, dir)

	failing := &flaky{Store: store, broken: true}
	syncer.Store = failing

	if _, err := syncer.Sync(ctx); err == nil {
		t.Fatalf("a failed publication was reported as applied")
	}

	if skills, err := store.ListSkills(ctx); err != nil || len(skills) != 0 {
		t.Fatalf("unexpected skills after the failure: %+v %v", skills, err)
	}

	failing.broken = false

	outcome, err := syncer.Sync(ctx)
	if err != nil || !outcome.OK || !slices.Contains(outcome.Added, "skill charte") {
		t.Fatalf("the failed publication was not tried again: %+v, %+v", outcome, err)
	}

	if skills, err := store.ListSkills(ctx); err != nil || len(skills) != 1 {
		t.Fatalf("the skill was not published: %+v %v", skills, err)
	}

	disabled, err := store.DefinitionsDisabled(ctx, model.DefinitionSkill)
	if err != nil || !disabled["charte"] {
		t.Fatalf("the skill published at the second try is turned on: %v %v", disabled, err)
	}

	// The template, published before the failure, did not become one made
	// by hand, which would be in use.
	if disabled, err := store.DefinitionsDisabled(ctx, model.DefinitionTemplate); err != nil || !disabled["csv"] {
		t.Errorf("the template published before the failure is turned on: %v %v", disabled, err)
	}

	// A new module is installed disabled.
	if modules, err := store.ListShellModules(ctx); err != nil || len(modules) != 1 || modules[0].Enabled {
		t.Errorf("unexpected modules: %+v %v", modules, err)
	}

	skills := &service.Skills{Store: store}

	for _, id := range []string{"admin:charte", "admin:charte@1"} {
		if _, err := skills.Load(ctx, &model.Workspace{}, model.Manifest{}, id); !errors.Is(err, port.ErrNotFound) {
			t.Errorf("%s is loaded while turned off: %v", id, err)
		}
	}

	if err := store.SetDefinitionEnabled(ctx, model.DefinitionSkill, "charte", true); err != nil {
		t.Fatalf("%+v", err)
	}

	for _, id := range []string{"admin:charte", "admin:charte@1"} {
		if content, err := skills.Load(ctx, &model.Workspace{}, model.Manifest{}, id); err != nil || content == "" {
			t.Errorf("%s is not loaded once turned on: %v", id, err)
		}
	}
}

// baseArchive is a gzipped tar archive of one file.
func baseArchive() []byte {
	var buf bytes.Buffer

	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	_ = tw.WriteHeader(&tar.Header{Name: "lib.txt", Mode: 0o644, Size: 3, Typeflag: tar.TypeReg})
	_, _ = tw.Write([]byte("lib"))
	_ = tw.Close()
	_ = gz.Close()

	return buf.Bytes()
}

// A template suggests up to three first messages, which an export keeps.
func TestTemplate_Starters(t *testing.T) {
	syncer, store, dir := setup(t)
	write(t, dir, "templates/csv/template.yaml", "name: Analyse CSV\nstarters:\n  - \" Résume data.csv \"\n  - Trace un diagramme\n")

	if _, err := syncer.Sync(t.Context()); err != nil {
		t.Fatalf("%+v", err)
	}

	template, err := store.PublishedTemplate(t.Context(), "csv")
	if err != nil || !slices.Equal(template.Spec.Starters, []string{"Résume data.csv", "Trace un diagramme"}) {
		t.Fatalf("starters: %+v, %+v", template, err)
	}

	out := filepath.Join(t.TempDir(), "export")
	if _, err := definitions.Export(t.Context(), store, out); err != nil {
		t.Fatalf("%+v", err)
	}

	raw, _ := os.ReadFile(filepath.Join(out, "templates", "csv", "template.yaml"))
	if !strings.Contains(string(raw), "- Résume data.csv") {
		t.Errorf("the export lost the starters: %s", raw)
	}

	for name, starters := range map[string]string{
		"four": "[a, b, c, d]", "an empty one": "[\" \"]", "twice the same": "[a, a]", "a long one": "[\"" + strings.Repeat("a", definitions.MaxStarter+1) + "\"]",
	} {
		write(t, dir, "templates/csv/template.yaml", "name: Analyse CSV\nstarters: "+starters+"\n")

		_, problems, err := definitions.Load(dir, nil, nil)
		if err != nil || len(problems) != 1 || !strings.Contains(problems[0], "starters") {
			t.Errorf("%s: %q, %+v", name, problems, err)
		}
	}
}
