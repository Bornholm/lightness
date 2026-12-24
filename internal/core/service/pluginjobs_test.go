package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	gormstore "github.com/bornholm/lightness/internal/adapter/gorm"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/policy"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/sdk/plugin/settings"
)

// jobRunner is a plugin whose runs a test drives.
type jobRunner struct {
	started chan service.PluginRun
	// next ends the run in progress.
	next chan error
}

func (r *jobRunner) RunJob(ctx context.Context, run service.PluginRun) error {
	r.started <- run
	select {
	case err := <-r.next:
		return err
	case <-ctx.Done():
		return &service.RemoteFailure{Kind: service.RemoteCancelled}
	}
}

func (r *jobRunner) PreviewJob(_ context.Context, run service.PluginRun) (*service.PluginTable, error) {
	return &service.PluginTable{Message: run.Objects[0].Name + " " + run.Locations[0].ID}, nil
}

type jobEnv struct {
	t       *testing.T
	store   *gormstore.Store
	objects *service.PluginObjects
	jobs    *service.PluginJobs
	runner  *jobRunner
	kind    service.PluginObjectKind
	stop    func()

	mu     sync.Mutex
	now    time.Time
	status service.PluginStatus
}

func newJobEnv(t *testing.T) *jobEnv {
	t.Helper()

	store, err := gormstore.Open(filepath.Join(t.TempDir(), "jobs.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	e := &jobEnv{t: t, store: store, now: time.Now(), runner: &jobRunner{started: make(chan service.PluginRun, 4), next: make(chan error)}}
	e.status = service.PluginStatus{
		ID: "library", State: service.PluginReady, Job: &service.PluginJobInfo{Label: "Indexer", Interval: time.Hour, Preview: true},
		Objects: []settings.ObjectType{{
			ID: "collection", Label: "Collection", Plural: "Collections", Scopes: []settings.ObjectScope{settings.ScopeInstance},
			Fields: []settings.ObjectField{{Name: "location", Label: "Emplacement", Type: settings.FieldLocation, Required: true}},
		}},
	}
	e.objects = &service.PluginObjects{
		Store: store, Locations: store,
		Plugins: func() []service.PluginStatus {
			e.mu.Lock()
			defer e.mu.Unlock()
			return []service.PluginStatus{e.status}
		},
		Now: func() time.Time { e.mu.Lock(); defer e.mu.Unlock(); return e.now },
	}
	e.jobs = &service.PluginJobs{Objects: e.objects, Runner: e.runner}
	e.objects.Changed = e.jobs.Changed

	for _, id := range []string{"l1", "l2"} {
		if err := store.SaveReadLocation(t.Context(), &model.ReadLocation{ID: id, Name: id, Kind: "s3", Enabled: true}); err != nil {
			t.Fatal(err)
		}
	}
	if e.kind, err = e.objects.Kind("library", "collection"); err != nil {
		t.Fatal(err)
	}

	return e
}

func (e *jobEnv) start() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); e.jobs.Run(ctx) }()

	var once sync.Once
	e.stop = func() { once.Do(func() { cancel(); <-done }) }
	e.t.Cleanup(e.stop)
}

func (e *jobEnv) save(id, name, location string) *model.PluginObject {
	e.t.Helper()

	object, err := e.objects.Save(e.t.Context(), e.kind, "", service.PluginObjectInput{ID: id, Name: name, Enabled: true, Values: json.RawMessage(`{"location":"` + location + `"}`)})
	if err != nil {
		e.t.Fatal(err)
	}

	return object
}

func (e *jobEnv) started() service.PluginRun {
	e.t.Helper()

	select {
	case run := <-e.runner.started:
		return run
	case <-time.After(10 * time.Second):
		e.t.Fatal("no run started")
	}

	return service.PluginRun{}
}

func (e *jobEnv) quiet() {
	e.t.Helper()

	select {
	case run := <-e.runner.started:
		e.t.Fatalf("a run started: %+v", run)
	case <-time.After(150 * time.Millisecond):
	}
}

func (e *jobEnv) outcome(want model.PluginJobOutcome) *model.PluginJob {
	e.t.Helper()

	var job *model.PluginJob
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		var err error
		if job, err = e.store.GetPluginJob(e.t.Context(), "library"); err == nil && job.Outcome == want && !e.jobs.Running("library") {
			return job
		}
	}
	e.t.Fatalf("job = %+v, want %s", job, want)

	return nil
}

// advance moves the clock, and has the scheduler look at it. A change of
// nothing asks for no run.
func (e *jobEnv) advance(d time.Duration) {
	e.mu.Lock()
	e.now = e.now.Add(d)
	e.mu.Unlock()
	e.stop()
	e.start()
}

func TestPluginJobsFollowTheIntervalAndTheChanges(t *testing.T) {
	e := newJobEnv(t)
	e.start()

	// Without object there is nothing to do.
	e.quiet()

	first := e.save("", "Devis", "l1")
	run := e.started()
	if len(run.Objects) != 1 || run.Objects[0].Name != "Devis" || len(run.Locations) != 1 || run.Locations[0].ID != "l1" {
		t.Fatalf("run = %+v", run)
	}
	run.Report(first.ID, service.PluginReport{State: "ready", Counters: []model.PluginCounter{{Label: "Fichiers", Value: 3}}, ConfirmKey: "k1", ConfirmMessage: "Retirer ?"})
	run.Report("nobody", service.PluginReport{State: "ready"})

	// A change replaces the run in progress.
	second := e.save("", "Notes", "l2")
	if run = e.started(); len(run.Objects) != 2 || len(run.Locations) != 2 {
		t.Fatalf("run = %+v", run)
	}
	e.runner.next <- nil
	e.outcome(model.PluginJobDone)
	e.quiet()

	views, err := e.objects.List(t.Context(), e.kind, "")
	if err != nil || len(views) != 2 || views[0].State.State != "ready" || !views[0].State.Waiting() || views[0].State.Counters[0].Value != 3 || views[1].State.State != "" {
		t.Fatalf("views = %+v, %v", views, err)
	}

	// The confirmation goes with the next run, and ends once a report no longer asks.
	if err := e.objects.Confirm(t.Context(), e.kind, "", first.ID, "old"); !errors.Is(err, port.ErrConflict) {
		t.Errorf("another key: %v", err)
	}
	if err := e.objects.Confirm(t.Context(), e.kind, "", first.ID, "k1"); err != nil {
		t.Fatal(err)
	}
	run = e.started()
	if run.Objects[0].Confirmed != "k1" || run.Objects[1].Confirmed != "" {
		t.Errorf("confirmed = %+v", run.Objects)
	}
	run.Report(first.ID, service.PluginReport{State: "warning"})
	e.runner.next <- nil
	e.outcome(model.PluginJobDone)
	if states, _ := e.store.PluginObjectStates(t.Context(), "library"); states[first.ID].Confirmed != "" || states[first.ID].Waiting() || states[first.ID].State != "warning" {
		t.Errorf("states = %+v", states)
	}

	// The interval.
	e.advance(59 * time.Minute)
	e.quiet()
	e.advance(2 * time.Minute)
	e.started()

	// Asking lets the run end, and another one follows.
	e.jobs.Ask("library")
	e.quiet()
	e.runner.next <- nil
	e.started()

	// A failure is tried again sooner.
	e.runner.next <- &service.RemoteFailure{Kind: service.RemoteFailed, Detail: "disque plein"}
	if job := e.outcome(model.PluginJobFailed); job.Message != "disque plein" {
		t.Errorf("message = %q", job.Message)
	}
	e.advance(4 * time.Minute)
	e.quiet()
	e.advance(2 * time.Minute)
	e.started()

	// A restart cuts the run short: it resumes at once.
	e.stop()
	if job, _ := e.store.GetPluginJob(t.Context(), "library"); job.Outcome != model.PluginJobRunning {
		t.Errorf("job = %+v", job)
	}
	e.start()
	e.started()
	e.runner.next <- nil
	e.outcome(model.PluginJobDone)

	// The last deletion still runs, for the plugin to forget. Then nothing.
	for left, id := range []string{second.ID, first.ID} {
		if err := e.objects.Delete(t.Context(), e.kind, "", id); err != nil {
			t.Fatal(err)
		}
		if run = e.started(); len(run.Objects) != 1-left {
			t.Errorf("run = %+v", run.Objects)
		}
	}
	e.runner.next <- nil
	e.outcome(model.PluginJobDone)
	e.advance(24 * time.Hour)
	e.quiet()
}

// hookedLocations calls a function while the objects of a run are read.
type hookedLocations struct {
	port.ReadLocationStore
	hook func()
}

func (h *hookedLocations) ListReadLocations(ctx context.Context, ownerID string) ([]model.ReadLocation, error) {
	if hook := h.hook; hook != nil {
		h.hook = nil
		hook()
	}

	return h.ReadLocationStore.ListReadLocations(ctx, ownerID)
}

// A change while a run reads its objects stops that run: it does not work for
// an hour on an object that is gone.
func TestPluginJobsSeeAChangeWhileTheyStart(t *testing.T) {
	e := newJobEnv(t)
	object := e.save("", "Devis", "l1")

	e.objects.Locations = &hookedLocations{ReadLocationStore: e.store, hook: func() {
		if err := e.objects.Delete(t.Context(), e.kind, "", object.ID); err != nil {
			t.Error(err)
		}
	}}
	e.start()

	run := e.started()
	if len(run.Objects) != 0 {
		run = e.started()
	}
	if len(run.Objects) != 0 {
		t.Fatalf("run = %+v", run.Objects)
	}
	e.runner.next <- nil
	e.outcome(model.PluginJobDone)
}

func TestInvalidObjectsAreKeptAside(t *testing.T) {
	e := newJobEnv(t)

	for name, input := range map[string]service.PluginObjectInput{
		"no name":          {Values: json.RawMessage(`{"location":"l1"}`)},
		"no location":      {Name: "a", Values: json.RawMessage(`{}`)},
		"unknown location": {Name: "a", Values: json.RawMessage(`{"location":"l9"}`)},
		"unknown field":    {Name: "a", Values: json.RawMessage(`{"location":"l1","owner":"alice"}`)},
	} {
		var fault *service.PluginObjectError
		if _, err := e.objects.Save(t.Context(), e.kind, "", input); !errors.As(err, &fault) {
			t.Errorf("%s: %v", name, err)
		}
	}

	object := e.save("", "Devis", "l1")
	e.save("", "Notes", "l2")

	// An object of a user is not one of the instance.
	theirs := &model.PluginObject{PluginID: "library", Type: "collection", OwnerID: "alice", Name: "Privé", Values: `{"location":"l1"}`, Enabled: true}
	if err := e.store.SavePluginObject(t.Context(), theirs); err != nil {
		t.Fatal(err)
	}
	if _, err := e.objects.Get(t.Context(), e.kind, "", theirs.ID); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("the object of a user: %v", err)
	}
	if err := e.objects.Delete(t.Context(), e.kind, "", theirs.ID); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("deletion of the object of a user: %v", err)
	}

	using, err := e.objects.UsingLocation(t.Context(), "l1")
	if err != nil || len(using) != 2 {
		t.Errorf("using = %+v, %v", using, err)
	}

	// A new version of the plugin asks for a text more.
	e.mu.Lock()
	e.status.Objects[0].Fields = append(e.status.Objects[0].Fields, settings.ObjectField{Name: "description", Label: "Description", Type: settings.FieldString, Required: true})
	e.mu.Unlock()
	kind, _ := e.objects.Kind("library", "collection")

	if _, err := e.objects.Save(t.Context(), kind, "", service.PluginObjectInput{ID: object.ID, Name: "Devis", Enabled: true, Values: json.RawMessage(`{"location":"l1","description":"Les devis"}`)}); err != nil {
		t.Fatal(err)
	}
	views, err := e.objects.List(t.Context(), kind, "")
	if err != nil || len(views) != 2 || views[0].Invalid != nil || views[1].Invalid == nil || views[1].Invalid.Path != "description" {
		t.Fatalf("views = %+v, %v", views, err)
	}

	e.start()
	if run := e.started(); len(run.Objects) != 1 || run.Objects[0].ID != object.ID {
		t.Errorf("run = %+v", run.Objects)
	}

	table, err := e.jobs.Preview(t.Context(), kind, "", service.PluginObjectInput{Name: "Essai", Values: json.RawMessage(`{"location":"l2","description":"x"}`)})
	if err != nil || table.Message != "Essai l2" {
		t.Errorf("table = %+v, %v", table, err)
	}
}

// A plugin that is refused runs nothing: no page announces a run.
func TestPluginJobsOfARefusedPlugin(t *testing.T) {
	e := newJobEnv(t)
	e.status.State = service.PluginRefused
	e.start()
	e.save("", "Devis", "l1")
	e.quiet()
	for deadline := time.Now().Add(5 * time.Second); e.jobs.Running("library"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("a run is announced")
		}
	}
}

// An answer counts once: the same request made again needs another one.
func TestAConfirmationEndsWithItsRequest(t *testing.T) {
	e := newJobEnv(t)
	object := e.save("", "Devis", "l1")

	report := func(key string) model.PluginObjectState {
		t.Helper()
		if err := e.store.ReportPluginObject(t.Context(), &model.PluginObjectState{ObjectID: object.ID, State: "warning", ConfirmKey: key, ReportedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		states, err := e.store.PluginObjectStates(t.Context(), "library")
		if err != nil {
			t.Fatal(err)
		}

		return states[object.ID]
	}

	report("k")
	if err := e.store.ConfirmPluginObject(t.Context(), object.ID, "k"); err != nil {
		t.Fatal(err)
	}
	if state := report("k"); state.Waiting() || state.Confirmed != "k" {
		t.Errorf("the answer was lost: %+v", state)
	}
	if state := report(""); state.Confirmed != "" {
		t.Errorf("the answer outlived its request: %+v", state)
	}
	if state := report("k"); !state.Waiting() {
		t.Errorf("the old answer was taken: %+v", state)
	}
}

// The plugin may have changed while the server was stopped: its job runs once
// when the server starts, whatever the interval, and not without object.
func TestPluginJobsRunWhenTheServerStarts(t *testing.T) {
	e := newJobEnv(t)
	e.start()
	object := e.save("", "Devis", "l1")
	e.started()
	e.runner.next <- nil
	e.outcome(model.PluginJobDone)

	restart := func() {
		e.stop()
		e.jobs = &service.PluginJobs{Objects: e.objects, Runner: e.runner}
		e.objects.Changed = e.jobs.Changed
		e.advance(time.Minute)
	}

	restart()
	e.started()
	e.runner.next <- nil
	e.outcome(model.PluginJobDone)
	e.advance(time.Minute)
	e.quiet()

	if err := e.objects.Delete(t.Context(), e.kind, "", object.ID); err != nil {
		t.Fatal(err)
	}
	e.started()
	e.runner.next <- nil
	e.outcome(model.PluginJobDone)
	restart()
	e.quiet()
}

// A user who changes their objects does not hold back the run in progress: it
// has a minute first.
func TestAPersonalChangeLeavesTheRunItsShare(t *testing.T) {
	e := newJobEnv(t)
	e.start()
	e.save("", "Devis", "l1")
	e.started()

	for range 3 {
		e.jobs.Changed("library", true)
	}
	e.quiet()

	e.mu.Lock()
	e.now = e.now.Add(time.Minute)
	e.mu.Unlock()
	e.jobs.Ask("library") // has the scheduler look at the clock
	e.started()
	e.quiet()

	// Later in a run, a change counts at once.
	e.mu.Lock()
	e.now = e.now.Add(2 * time.Minute)
	e.mu.Unlock()
	e.jobs.Changed("library", true)
	e.started()
}

// Settings of the instance the plugin no longer accepts keep its job from
// running. The page says so once, whatever the clock.
func TestPluginJobsRefusedByThePolicy(t *testing.T) {
	e := newJobEnv(t)
	e.status.Settings = &settings.Settings{Label: "Limites", Fields: []settings.Field{{Name: "files", Label: "Fichiers", Type: settings.FieldInteger, Default: 7}}}
	e.objects.Principals = func(context.Context, string) (*service.Principal, error) {
		return &service.Principal{User: &model.User{ID: "alice"}, Policies: policy.Set{Instance: &model.Policy{Document: model.PolicyDocument{
			Plugins: map[string]model.PluginValues{"library": {"gone": json.RawMessage("1")}},
		}}}}, nil
	}
	if err := e.store.SavePluginObject(t.Context(), &model.PluginObject{PluginID: "library", Type: "collection", OwnerID: "alice", Name: "Notes", Values: `{"location":"l1"}`, Enabled: true}); err != nil {
		t.Fatal(err)
	}

	e.start()
	first := e.outcome(model.PluginJobFailed)
	if !strings.Contains(first.Message, "politique de l'instance") {
		t.Fatalf("job = %+v", first)
	}
	e.advance(time.Hour)
	e.quiet()
	if again := e.outcome(model.PluginJobFailed); !again.EndedAt.Equal(first.EndedAt) {
		t.Errorf("recorded again at %v, first at %v", again.EndedAt, first.EndedAt)
	}
}
