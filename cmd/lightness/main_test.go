package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	gormstore "github.com/bornholm/lightness/internal/adapter/gorm"
)

// The maintenance commands are wired to the configuration: a backup of an
// instance restores into another one, and only once without -force.
func TestMaintenanceCommands(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "sauvegarde.tar.gz")

	t.Setenv("LIGHTNESS_STORAGE_DATABASE_DSN", filepath.Join(dir, "source.sqlite"))

	if err := run([]string{"backup", "-o", archive}); err != nil {
		t.Fatalf("backup: %+v", err)
	}

	info, err := os.Stat(archive)
	if err != nil {
		t.Fatalf("%+v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("the archive is readable by others: %v", info.Mode())
	}

	if err := run([]string{"verify", "-deep"}); err != nil {
		t.Fatalf("verify: %+v", err)
	}

	t.Setenv("LIGHTNESS_STORAGE_DATABASE_DSN", filepath.Join(dir, "cible.sqlite"))

	if err := run([]string{"restore", "-i", archive}); err != nil {
		t.Fatalf("restore: %+v", err)
	}

	// The refusal of a non-empty database is covered by the backup
	// package; here, -force only has to reach it.
	if err := run([]string{"restore", "-i", archive, "-force"}); err != nil {
		t.Fatalf("forced restore: %+v", err)
	}

	if err := run([]string{"restore"}); !errors.Is(err, errUsage) {
		t.Errorf("restore without -i: expected a usage error, got %v", err)
	}
	if err := run([]string{"inconnue"}); !errors.Is(err, errUsage) {
		t.Errorf("unknown command: expected a usage error, got %v", err)
	}
}

// The definitions commands check a directory, apply it to the database of
// the configuration, and write a database back as a directory.
func TestDefinitionsCommands(t *testing.T) {
	dir := t.TempDir()
	dsn := filepath.Join(dir, "base.sqlite")
	tree := filepath.Join(dir, "definitions")

	t.Setenv("LIGHTNESS_STORAGE_DATABASE_DSN", dsn)

	if err := run([]string{"definitions", "check"}); !errors.Is(err, errUsage) {
		t.Errorf("check without a directory: expected a usage error, got %v", err)
	}

	t.Setenv("LIGHTNESS_DEFINITIONS_DIR", tree)

	skill := filepath.Join(tree, "skills", "charte", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(skill), 0o755); err != nil {
		t.Fatalf("%+v", err)
	}

	if err := os.WriteFile(skill, []byte("---\nname: Charte\n---\n\nSans description.\n"), 0o600); err != nil {
		t.Fatalf("%+v", err)
	}

	for _, action := range []string{"check", "sync"} {
		if err := run([]string{"definitions", action}); !errors.Is(err, errProblems) {
			t.Errorf("%s of a wrong directory: expected a refusal, got %v", action, err)
		}
	}

	if err := os.WriteFile(skill, []byte("---\nname: Charte\ndescription: La charte.\n---\n\nÉcrire court.\n"), 0o600); err != nil {
		t.Fatalf("%+v", err)
	}

	// A check needs no database: it runs where there is only the directory.
	t.Setenv("LIGHTNESS_STORAGE_DATABASE_DSN", filepath.Join(dir, "absent", "base.sqlite"))

	if err := run([]string{"definitions", "check"}); err != nil {
		t.Errorf("check without a database: %+v", err)
	}

	if _, err := os.Stat(filepath.Join(dir, "absent")); err == nil {
		t.Errorf("check created a database")
	}

	t.Setenv("LIGHTNESS_STORAGE_DATABASE_DSN", dsn)

	for _, action := range []string{"check", "sync"} {
		if err := run([]string{"definitions", action}); err != nil {
			t.Fatalf("%s: %+v", action, err)
		}
	}

	store, err := gormstore.Open(dsn)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	skills, err := store.ListSkills(t.Context())
	_ = store.Close()

	if err != nil || len(skills) != 1 || skills[0].Key != "charte" {
		t.Fatalf("skills: %+v, %+v", skills, err)
	}

	out := filepath.Join(dir, "export")
	if err := run([]string{"definitions", "export", "-o", out}); err != nil {
		t.Fatalf("export: %+v", err)
	}

	if _, err := os.Stat(filepath.Join(out, "skills", "charte", "SKILL.md")); err != nil {
		t.Errorf("the export lacks the skill: %v", err)
	}

	if err := run([]string{"definitions", "export"}); !errors.Is(err, errUsage) {
		t.Errorf("export without -o: expected a usage error, got %v", err)
	}

	if err := run([]string{"definitions", "autre"}); !errors.Is(err, errUsage) {
		t.Errorf("unknown action: expected a usage error, got %v", err)
	}
}
