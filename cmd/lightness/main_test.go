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

// The module command installs a WebAssembly module of the shell in the
// database of the configuration, and refuses what the administration page
// refuses.
func TestModuleCommand(t *testing.T) {
	dir := t.TempDir()
	dsn := filepath.Join(dir, "base.sqlite")

	t.Setenv("LIGHTNESS_STORAGE_DATABASE_DSN", dsn)

	// The smallest module WASI runs: it exports _start and a memory.
	code := []byte{
		0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00,
		0x01, 0x04, 0x01, 0x60, 0x00, 0x00,
		0x03, 0x02, 0x01, 0x00,
		0x05, 0x03, 0x01, 0x00, 0x01,
		0x07, 0x13, 0x02, 0x06, 'm', 'e', 'm', 'o', 'r', 'y', 0x02, 0x00, 0x06, '_', 's', 't', 'a', 'r', 't', 0x00, 0x00,
		0x0a, 0x04, 0x01, 0x02, 0x00, 0x0b,
	}

	good := filepath.Join(dir, "outil.wasm")
	if err := os.WriteFile(good, code, 0o600); err != nil {
		t.Fatalf("%+v", err)
	}

	bad := filepath.Join(dir, "faux.wasm")
	if err := os.WriteFile(bad, []byte("pas un module"), 0o600); err != nil {
		t.Fatalf("%+v", err)
	}

	if err := run([]string{"module", "-name", "outil", "-description", "Un outil", "-i", good}); err != nil {
		t.Fatalf("module: %+v", err)
	}

	if err := run([]string{"module", "-name", "faux", "-i", bad}); !errors.Is(err, errProblems) {
		t.Errorf("a file that is no module: expected a refusal, got %v", err)
	}

	// The name of a command of the shell is taken.
	if err := run([]string{"module", "-name", "ls", "-i", good}); !errors.Is(err, errProblems) {
		t.Errorf("the name of a command of the shell: expected a refusal, got %v", err)
	}

	if err := run([]string{"module", "-name", "outil"}); !errors.Is(err, errUsage) {
		t.Errorf("module without -i: expected a usage error, got %v", err)
	}

	store, err := gormstore.Open(dsn)
	if err != nil {
		t.Fatalf("%+v", err)
	}
	defer func() { _ = store.Close() }()

	modules, err := store.ListShellModules(t.Context())
	if err != nil || len(modules) != 1 || modules[0].Name != "outil" || modules[0].Description != "Un outil" || !modules[0].Enabled {
		t.Fatalf("modules: %+v, %+v", modules, err)
	}
}
