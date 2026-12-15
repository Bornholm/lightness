package gorm

import (
	"errors"
	"testing"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
)

// The catalogue of shell modules is capped when a module is added, not when
// one is replaced, and a module goes away with its code.
func TestShellModules(t *testing.T) {
	store := newTestStore(t)
	ctx := t.Context()

	save := func(name, digest string) error {
		return store.SaveShellModule(ctx, &model.ShellModule{Name: name, SHA256: digest, Enabled: true}, []byte("code of "+digest), nil, 2)
	}

	if err := errors.Join(save("a", "d1"), save("b", "d2")); err != nil {
		t.Fatalf("%+v", err)
	}

	if err := save("c", "d3"); !errors.Is(err, port.ErrConflict) {
		t.Fatalf("a module past the cap: %v", err)
	}

	if err := save("a", "d4"); err != nil {
		t.Fatalf("replacing a module of a full catalogue: %+v", err)
	}

	if _, _, err := store.GetShellModuleCode(ctx, "d1"); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("the replaced code is still served: %v", err)
	}

	module, code, err := store.GetShellModuleCode(ctx, "d4")
	if err != nil || module.Name != "a" || string(code) != "code of d4" {
		t.Fatalf("unexpected code: %+v, %q, %v", module, code, err)
	}

	if err := store.SetShellModuleEnabled(ctx, "a", false); err != nil {
		t.Fatalf("%+v", err)
	}

	if module, err := store.GetShellModule(ctx, "a"); err != nil || module.Enabled {
		t.Errorf("the module is still enabled: %+v, %v", module, err)
	}

	if err := store.SetShellModuleEnabled(ctx, "zzz", true); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("enabling a missing module: %v", err)
	}

	if err := store.DeleteShellModule(ctx, "a"); err != nil {
		t.Fatalf("%+v", err)
	}

	if err := store.DeleteShellModule(ctx, "a"); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("deleting a missing module: %v", err)
	}

	if _, _, err := store.GetShellModuleCode(ctx, "d4"); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("the code outlived its module: %v", err)
	}

	if _, _, err := store.GetShellModuleCode(ctx, "d2"); err != nil {
		t.Fatalf("%+v", err)
	}

	if modules, err := store.ListShellModules(ctx); err != nil || len(modules) != 1 || modules[0].Name != "b" {
		t.Errorf("unexpected catalogue: %+v, %v", modules, err)
	}

	// The same code under two names is served while one of them is enabled,
	// whichever comes first by name.
	if err := save("a", "d2"); err != nil {
		t.Fatalf("%+v", err)
	}

	for _, disabled := range []string{"a", "b"} {
		for _, name := range []string{"a", "b"} {
			if err := store.SetShellModuleEnabled(ctx, name, name != disabled); err != nil {
				t.Fatalf("%+v", err)
			}
		}

		if _, code, err := store.GetShellModuleCode(ctx, "d2"); err != nil || string(code) != "code of d2" {
			t.Errorf("with %s disabled, the shared code is not served: %q, %v", disabled, code, err)
		}
	}

	// A replaced module keeps its state: b is disabled here.
	if err := save("b", "d5"); err != nil {
		t.Fatalf("%+v", err)
	}

	if _, _, err := store.GetShellModuleCode(ctx, "d5"); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("replacing a disabled module enabled it: %v", err)
	}

	if err := store.DeleteShellModule(ctx, "a"); err != nil {
		t.Fatalf("%+v", err)
	}

	// One slot is free again.
	if err := save("c", "d3"); err != nil {
		t.Errorf("adding after a deletion: %+v", err)
	}
}
