package plugin

import (
	"context"
	"log/slog"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
	supervisor "github.com/bornholm/lightness/internal/plugin"
	sdk "github.com/bornholm/lightness/sdk/plugin"
)

// Jobs adapts a supervisor to service.PluginRunner.
type Jobs struct {
	Supervisor *supervisor.Supervisor
	Readers    port.ReaderFactory
	Log        *slog.Logger
}

var _ service.PluginRunner = (*Jobs)(nil)

func (j *Jobs) prepare(ctx context.Context, run service.PluginRun) supervisor.JobRun {
	out := NewFiles(ctx, j.Log.With("plugin", run.PluginID), j.Readers, run.Locations).Run()
	out.Objects = toObjects(run.Objects)

	if run.Report != nil {
		out.Report = func(id string, report sdk.Report) { run.Report(id, toReport(report)) }
	}

	return out
}

func toObjects(objects []service.PluginRunObject) []supervisor.Object {
	out := make([]supervisor.Object, 0, len(objects))
	for _, object := range objects {
		out = append(out, supervisor.Object{
			ID: object.ID, Type: object.Type, Name: object.Name, Values: object.Values, Confirmed: object.Confirmed,
			Group: object.Group, Settings: object.Settings,
		})
	}

	return out
}

func toReport(report sdk.Report) service.PluginReport {
	out := service.PluginReport{State: string(report.State), Message: report.Message}
	for _, counter := range report.Counters {
		out.Counters = append(out.Counters, model.PluginCounter{Label: counter.Label, Value: counter.Value, Bytes: counter.Bytes})
	}
	if c := report.Confirmation; c != nil {
		out.ConfirmKey, out.ConfirmMessage = c.Key, c.Message
	}

	return out
}

// RunJob implements service.PluginRunner.
func (j *Jobs) RunJob(ctx context.Context, run service.PluginRun) error {
	if err := j.Supervisor.RunJob(ctx, run.PluginID, j.prepare(ctx, run)); err != nil {
		return translate(err)
	}

	return nil
}

// PreviewJob implements service.PluginRunner.
func (j *Jobs) PreviewJob(ctx context.Context, run service.PluginRun) (*service.PluginTable, error) {
	table, err := j.Supervisor.PreviewJob(ctx, run.PluginID, j.prepare(ctx, run))
	if err != nil {
		return nil, translate(err)
	}

	return &service.PluginTable{Columns: table.Columns, Rows: table.Rows, Message: table.Message}, nil
}
