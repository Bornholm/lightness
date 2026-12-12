package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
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
