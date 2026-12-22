package gorm

import (
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
)

// A database upgraded from a version without first steps spares whoever has a
// workspace; the others, and the users to come, get the list and the tour.
func TestMigrateOnboarding(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.sqlite")
	ctx := t.Context()

	store, err := Open(path)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if err := store.CreateWorkspace(ctx, &model.Workspace{ID: "w1", OwnerID: "ancienne", Name: "Ventes", StorageID: "s1", Status: model.WorkspaceActive}); err != nil {
		t.Fatalf("%+v", err)
	}

	// Back to the schema of the previous version.
	if err := store.db.Migrator().DropTable(&model.UserOnboarding{}); err != nil {
		t.Fatalf("%+v", err)
	}

	reopen := func() *Store {
		t.Helper()

		if err := store.Close(); err != nil {
			t.Fatalf("%+v", err)
		}

		next, err := Open(path)
		if err != nil {
			t.Fatalf("%+v", err)
		}

		return next
	}

	store = reopen()

	steps, err := store.OnboardingSteps(ctx, "ancienne")
	if err != nil {
		t.Fatalf("%+v", err)
	}

	for _, step := range []model.OnboardingStep{model.OnboardingTour, model.OnboardingHidden, model.OnboardingWorkspace} {
		if _, ok := steps[step]; !ok {
			t.Errorf("the owner of a workspace misses %q", step)
		}
	}

	if steps, _ := store.OnboardingSteps(ctx, "nouvelle"); len(steps) != 0 {
		t.Errorf("a user without a workspace has %v", steps)
	}

	// The next start changes nothing: a workspace made since does not count.
	if err := store.CreateWorkspace(ctx, &model.Workspace{ID: "w2", OwnerID: "nouvelle", Name: "Achats", StorageID: "s1", Status: model.WorkspaceActive}); err != nil {
		t.Fatalf("%+v", err)
	}

	store = reopen()
	t.Cleanup(func() { _ = store.Close() })

	if steps, _ := store.OnboardingSteps(ctx, "nouvelle"); len(steps) != 0 {
		t.Errorf("a second start gave %v to a new user", steps)
	}
}

func TestOnboardingSteps(t *testing.T) {
	store := newTestStore(t)
	ctx := t.Context()
	first := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)

	add := func(user string, step model.OnboardingStep, at time.Time) {
		if err := store.AddOnboardingStep(ctx, user, step, at); err != nil {
			t.Errorf("%+v", err)
		}
	}

	// Steps done at once are all kept.
	var wg sync.WaitGroup
	for _, step := range []model.OnboardingStep{model.OnboardingWorkspace, model.OnboardingModel, model.OnboardingTour} {
		wg.Go(func() { add("alice", step, first) })
	}
	wg.Wait()

	// A step done again keeps its date.
	add("alice", model.OnboardingModel, first.Add(time.Hour))
	add("bob", model.OnboardingTour, first)

	steps, err := store.OnboardingSteps(ctx, "alice")
	if err != nil || len(steps) != 3 || !steps[model.OnboardingModel].Equal(first) {
		t.Fatalf("steps of alice: %v, %+v", steps, err)
	}

	if err := store.RemoveOnboardingSteps(ctx, "alice", model.OnboardingTour); err != nil {
		t.Fatalf("%+v", err)
	}
	if steps, _ := store.OnboardingSteps(ctx, "alice"); len(steps) != 2 {
		t.Errorf("after one is removed: %v", steps)
	}

	if err := store.SwapOnboardingStep(ctx, "alice", model.OnboardingHidden, model.OnboardingModel, first); err != nil {
		t.Fatalf("%+v", err)
	}

	steps, _ = store.OnboardingSteps(ctx, "alice")
	if _, kept := steps[model.OnboardingModel]; kept || len(steps) != 2 || steps[model.OnboardingHidden].IsZero() {
		t.Errorf("after a swap: %v", steps)
	}

	if err := store.RemoveOnboardingSteps(ctx, "alice"); err != nil {
		t.Fatalf("%+v", err)
	}
	if steps, _ := store.OnboardingSteps(ctx, "alice"); len(steps) != 0 {
		t.Errorf("after a reset: %v", steps)
	}
	if steps, _ := store.OnboardingSteps(ctx, "bob"); len(steps) != 1 {
		t.Errorf("the reset of alice changed bob: %v", steps)
	}
}

func TestInstanceSetting(t *testing.T) {
	store := newTestStore(t)
	ctx := t.Context()

	for _, want := range []string{"", "analyse-csv", "autre", ""} {
		if err := store.SaveInstanceSetting(ctx, model.SettingExampleTemplate, want); err != nil {
			t.Fatalf("%+v", err)
		}

		if got, err := store.InstanceSetting(ctx, model.SettingExampleTemplate); err != nil || got != want {
			t.Errorf("setting: %q, %+v, expected %q", got, err, want)
		}
	}

	if got, err := store.InstanceSetting(ctx, "inconnu"); err != nil || got != "" {
		t.Errorf("an unknown setting: %q, %+v", got, err)
	}
}
