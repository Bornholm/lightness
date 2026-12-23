package service

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

// PluginRun is what one run of the job of a plugin gets.
type PluginRun struct {
	PluginID  string
	Objects   []PluginRunObject
	Locations []model.ReadLocation
	// Report receives what the job says of an object.
	Report func(objectID string, report PluginReport)
}

// PluginReport is what a job says of an object.
type PluginReport struct {
	State          string
	Message        string
	Counters       []model.PluginCounter
	ConfirmKey     string
	ConfirmMessage string
}

// PluginTable is what a preview shows.
type PluginTable struct {
	Columns []string
	Rows    [][]string
	Message string
}

// PluginRunner runs the jobs of the plugins. Its errors are *RemoteFailure.
type PluginRunner interface {
	RunJob(ctx context.Context, run PluginRun) error
	PreviewJob(ctx context.Context, run PluginRun) (*PluginTable, error)
}

const (
	pluginJobTick = 30 * time.Second
	// pluginJobRetry is how soon a failed run starts again, unless the
	// interval of the job is shorter.
	pluginJobRetry = 5 * time.Minute
	// pluginJobShare is how long a run goes on after a user changes an object
	// of theirs: nobody holds back the work of the others by changing theirs
	// again and again.
	pluginJobShare = time.Minute
	// pluginPreviewTimeout bounds a preview: somebody waits for it.
	pluginPreviewTimeout = time.Minute
)

// PluginJobs runs the jobs of the plugins: when the server starts, at their
// interval, when their objects change, and when somebody asks. One run at a time for each plugin.
type PluginJobs struct {
	Objects *PluginObjects
	Runner  PluginRunner
	Log     *slog.Logger

	mu      sync.Mutex
	runs    map[string]*pluginRun
	asked   map[string]bool
	wake    chan struct{}
	running sync.WaitGroup
	// since is when the server started.
	since time.Time
}

type pluginRun struct {
	cancel   context.CancelFunc
	started  time.Time
	replaced bool
	// stale is set when the objects changed and the run may go on for its
	// share of time.
	stale bool
}

func (j *PluginJobs) init() {
	if j.runs == nil {
		j.runs, j.asked, j.wake = map[string]*pluginRun{}, map[string]bool{}, make(chan struct{}, 1)
	}
}

func (j *PluginJobs) log() *slog.Logger {
	if j.Log != nil {
		return j.Log
	}

	return slog.Default()
}

// Ask has the job of a plugin run soon. A run in progress goes on, and
// another one follows it.
func (j *PluginJobs) Ask(pluginID string) {
	j.ask(pluginID, false)
}

// Changed has the job of a plugin start again with its objects as they are
// now. What the run in progress did is not lost: a job resumes. After a
// personal change, the run in progress first gets its share of time.
func (j *PluginJobs) Changed(pluginID string, personal bool) {
	if personal {
		j.mu.Lock()
		if run := j.runs[pluginID]; run != nil && j.Objects.now().Before(run.started.Add(pluginJobShare)) {
			run.stale = true
		}
		stale := j.runs[pluginID] != nil && j.runs[pluginID].stale
		j.mu.Unlock()
		if stale {
			j.ask(pluginID, false)

			return
		}
	}

	j.ask(pluginID, true)
}

// replaceStale stops the runs that had their share since a personal change.
func (j *PluginJobs) replaceStale() {
	now := j.Objects.now()

	j.mu.Lock()
	defer j.mu.Unlock()
	for _, run := range j.runs {
		if run.stale && !now.Before(run.started.Add(pluginJobShare)) {
			run.stale, run.replaced = false, true
			run.cancel()
		}
	}
}

func (j *PluginJobs) ask(pluginID string, replace bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.init()

	j.asked[pluginID] = true
	if run := j.runs[pluginID]; run != nil && replace {
		run.replaced = true
		run.cancel()
	}

	select {
	case j.wake <- struct{}{}:
	default:
	}
}

// Running tells whether the job of a plugin is running, or about to.
func (j *PluginJobs) Running(pluginID string) bool {
	j.mu.Lock()
	defer j.mu.Unlock()

	return j.runs[pluginID] != nil || j.asked[pluginID]
}

// Run starts the jobs when they are due, until ctx ends. It returns once the
// runs in progress ended.
func (j *PluginJobs) Run(ctx context.Context) {
	j.mu.Lock()
	j.init()
	wake := j.wake
	if j.since.IsZero() {
		j.since = j.Objects.now()
	}
	j.mu.Unlock()

	ticker := time.NewTicker(pluginJobTick)
	defer ticker.Stop()
	defer j.running.Wait()

	for {
		j.replaceStale()
		j.start(ctx)

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-wake:
		}
	}
}

// start starts every job that is due and not running.
func (j *PluginJobs) start(ctx context.Context) {
	if j.Objects.Plugins == nil || j.Runner == nil {
		return
	}

	for _, plugin := range j.Objects.Plugins() {
		// A plugin that crashed starts again with the call.
		if plugin.Job == nil || plugin.State == PluginRefused || ctx.Err() != nil {
			// A refused plugin does not run before the server starts again:
			// the pages must not announce it.
			j.mu.Lock()
			delete(j.asked, plugin.ID)
			j.mu.Unlock()

			continue
		}

		j.startOne(ctx, plugin)
	}
}

func (j *PluginJobs) startOne(ctx context.Context, plugin PluginStatus) {
	runCtx, cancel := context.WithCancel(ctx)
	run := &pluginRun{cancel: cancel, started: j.Objects.now()}

	// The run is known before its objects are read: a change from here on
	// stops it, and asks for another one.
	j.mu.Lock()
	if j.runs[plugin.ID] != nil {
		j.mu.Unlock()
		cancel()

		return
	}
	asked := j.asked[plugin.ID]
	delete(j.asked, plugin.ID)
	j.runs[plugin.ID] = run
	j.mu.Unlock()

	var due bool
	objects, locations, err := j.Objects.active(runCtx, plugin)
	if err == nil {
		due, err = j.due(runCtx, plugin, len(objects), asked)
	}

	// A policy to save again: the administrator learns it from the page of
	// the job, and the next look at the clock tries again.
	var refusal *RemoteFailure
	refused := errors.As(err, &refusal)
	if refused {
		if err := j.recordRefusal(ctx, plugin.ID); err != nil {
			j.log().ErrorContext(ctx, "plugin job not recorded", slog.String("plugin", plugin.ID), slog.Any("error", err))
		}
	}

	if err != nil || !due {
		cancel()

		j.mu.Lock()
		delete(j.runs, plugin.ID)
		replaced := run.replaced
		if asked && !refused {
			j.asked[plugin.ID] = true
		}
		j.mu.Unlock()

		if err != nil && !refused && !replaced && ctx.Err() == nil {
			j.log().ErrorContext(ctx, "plugin job not started", slog.String("plugin", plugin.ID), slog.Any("error", err))
		}

		return
	}

	j.running.Add(1)
	go func() {
		defer j.running.Done()
		defer cancel()
		j.run(runCtx, plugin, run, objects, locations)
	}()
}

// recordRefusal notes once that the settings of the policy keep a job from
// running.
func (j *PluginJobs) recordRefusal(ctx context.Context, pluginID string) error {
	const message = "la politique de l'instance contient des réglages que ce plugin n'accepte plus, enregistrez-la de nouveau"

	last, err := j.Objects.Store.GetPluginJob(ctx, pluginID)
	if err == nil && last.Outcome == model.PluginJobFailed && last.Message == message {
		return nil
	}
	if err != nil && !errors.Is(err, port.ErrNotFound) {
		return errors.WithStack(err)
	}

	job := &model.PluginJob{PluginID: pluginID, Outcome: model.PluginJobFailed, Message: message}
	if last != nil {
		job.Objects = last.Objects
	}
	job.StartedAt = j.Objects.now()
	job.EndedAt = job.StartedAt

	return errors.WithStack(j.Objects.Store.SavePluginJob(ctx, job))
}

// due tells whether the job of a plugin should run now.
func (j *PluginJobs) due(ctx context.Context, plugin PluginStatus, objects int, asked bool) (bool, error) {
	last, err := j.Objects.Store.GetPluginJob(ctx, plugin.ID)
	if errors.Is(err, port.ErrNotFound) {
		// Nothing to do, and nothing to forget.
		return objects > 0 || asked, nil
	}
	if err != nil {
		return false, errors.WithStack(err)
	}

	switch {
	case asked:
		return true, nil
	case last.Outcome == model.PluginJobRunning, last.Outcome == model.PluginJobReplaced:
		// A restart cut it short: it resumes.
		return true, nil
	case objects == 0 && last.Objects == 0 && last.Outcome == model.PluginJobDone:
		return false, nil
	case objects > 0 && last.EndedAt.Before(j.since):
		// The plugin may have another version, other settings or an empty
		// directory: it checks what it has.
		return true, nil
	}

	wait := plugin.Job.Interval
	if last.Outcome == model.PluginJobFailed {
		wait = min(wait, pluginJobRetry)
	}

	return !j.Objects.now().Before(last.EndedAt.Add(wait)), nil
}

func (j *PluginJobs) run(ctx context.Context, plugin PluginStatus, run *pluginRun, objects []PluginRunObject, locations []model.ReadLocation) {
	log := j.log().With(slog.String("plugin", plugin.ID))
	// The state of the run is written even once the server stops.
	store := context.WithoutCancel(ctx)

	job := &model.PluginJob{PluginID: plugin.ID, StartedAt: j.Objects.now(), Outcome: model.PluginJobRunning, Objects: len(objects)}

	defer func() {
		j.mu.Lock()
		delete(j.runs, plugin.ID)
		j.mu.Unlock()

		// Something may have asked for another run meanwhile.
		select {
		case j.wake <- struct{}{}:
		default:
		}
	}()

	if err := j.Objects.Store.SavePluginJob(store, job); err != nil {
		log.Error("plugin job not recorded", slog.Any("error", err))
	}

	err := j.Runner.RunJob(ctx, PluginRun{
		PluginID: plugin.ID, Objects: objects, Locations: locations,
		Report: func(id string, report PluginReport) {
			err := j.Objects.Store.ReportPluginObject(store, &model.PluginObjectState{
				ObjectID: id, State: report.State, Message: report.Message, Counters: report.Counters,
				ConfirmKey: report.ConfirmKey, ConfirmMessage: report.ConfirmMessage, ReportedAt: j.Objects.now(),
			})
			if err != nil {
				log.Error("plugin report not recorded", slog.Any("error", err))
			}
		},
	})

	j.mu.Lock()
	replaced := run.replaced
	j.mu.Unlock()

	switch {
	case err == nil:
		job.Outcome = model.PluginJobDone
	case replaced:
		job.Outcome = model.PluginJobReplaced
	case ctx.Err() != nil:
		// The server stops: the run stays marked as running, and resumes.
		return
	default:
		job.Outcome, job.Message = model.PluginJobFailed, jobFault(err)
	}

	job.EndedAt = j.Objects.now()
	if err := j.Objects.Store.SavePluginJob(store, job); err != nil {
		log.Error("plugin job not recorded", slog.Any("error", err))
	}
}

// jobFault says why a run failed, for an administrator.
func jobFault(err error) string {
	var failure *RemoteFailure
	if !errors.As(err, &failure) {
		return "erreur interne"
	}

	reason := "le plugin s'est arrêté"
	switch failure.Kind {
	case RemoteUnavailable:
		reason = "le plugin n'est pas disponible"
	case RemoteRefused, RemoteFailed:
		reason = failure.Detail
	}
	if failure.IncidentID != "" {
		reason += " (incident " + failure.IncidentID + ")"
	}

	return reason
}

// Preview shows what the job would do with an object of a user, or of the
// instance for an empty owner, as the form holds it, saved or not.
func (j *PluginJobs) Preview(ctx context.Context, kind PluginObjectKind, ownerID string, input PluginObjectInput) (*PluginTable, error) {
	if kind.Job == nil || !kind.Job.Preview || j.Runner == nil {
		return nil, errors.WithStack(port.ErrNotFound)
	}

	principal, err := j.Objects.owner(ctx, kind, ownerID)
	if err != nil {
		return nil, err
	}

	name, values, used, err := j.Objects.checkInput(ctx, kind, ownerID, input)
	if err != nil {
		return nil, err
	}

	known, err := j.Objects.locations(ctx, ownerID)
	if err != nil {
		return nil, err
	}

	object := PluginRunObject{ID: input.ID, Type: kind.ID, Name: name, Values: values}
	if principal != nil {
		object.Personal, object.Group = true, personalGroup(kind.PluginID, ownerID)
		if object.Settings, err = effectiveSettings(principal, PluginStatus{ID: kind.PluginID, Settings: kind.Settings}); err != nil {
			return nil, err
		}
	}

	run := PluginRun{PluginID: kind.PluginID, Objects: []PluginRunObject{object}}
	for _, id := range used {
		run.Locations = append(run.Locations, known[id])
	}

	ctx, cancel := context.WithTimeout(ctx, pluginPreviewTimeout)
	defer cancel()

	table, err := j.Runner.PreviewJob(ctx, run)

	return table, errors.WithStack(err)
}
