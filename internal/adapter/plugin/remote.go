// Package plugin presents the supervisor of the server plugins to the
// kernel. The kernel knows tools, effects and failures; how a plugin is
// launched and confined stays on the other side.
package plugin

import (
	"context"

	"github.com/pkg/errors"

	"github.com/bornholm/lightness/internal/core/service"
	supervisor "github.com/bornholm/lightness/internal/plugin"
	sdk "github.com/bornholm/lightness/sdk/plugin"
)

// Remote adapts a supervisor to service.RemoteTools.
type Remote struct {
	Supervisor *supervisor.Supervisor
}

var _ service.RemoteTools = (*Remote)(nil)

func toTool(tool supervisor.Tool, destinations []string) service.RemoteTool {
	effects := make([]string, 0, len(tool.Effects))
	for _, effect := range tool.Effects {
		effects = append(effects, string(effect))
	}

	return service.RemoteTool{
		Name: tool.Name, Plugin: tool.Plugin, Description: tool.Description, Input: tool.Input,
		Effects: effects, Destinations: destinations, Command: toCommand(tool.Command), ObjectType: tool.ObjectType,
	}
}

func toCommand(command *sdk.Command) *service.RemoteCommand {
	if command == nil {
		return nil
	}

	return &service.RemoteCommand{
		Name: command.Name, Description: command.Description, Hint: command.Hint,
		Argument: command.Argument, Prompt: command.Prompt,
	}
}

// Plugins implements service.RemoteTools.
func (r *Remote) Plugins() []service.PluginStatus {
	statuses := r.Supervisor.Plugins()
	plugins := make([]service.PluginStatus, 0, len(statuses))

	for _, status := range statuses {
		plugin := service.PluginStatus{
			ID: status.ID, Version: status.Version, SHA256: status.SHA256, State: string(status.State),
			Reason: status.Reason, IncidentID: status.IncidentID, Insecure: status.Insecure, Destinations: status.Destinations,
			Settings: status.Settings, Missing: status.Missing, Objects: status.Objects,
		}

		for _, path := range status.Absent {
			plugin.Absent = append(plugin.Absent, service.AbsentPath{Path: path, Without: status.Optional[path]})
		}

		if job := status.Job; job != nil {
			plugin.Job = &service.PluginJobInfo{Label: job.Label, Interval: job.Interval, Preview: job.Preview}
		}

		if network := status.Network; network != nil {
			plugin.Network = &service.PluginNetwork{
				Ports: append([]int(nil), network.Ports...), AllowedHosts: append([]string(nil), network.AllowedHosts...),
			}
		}

		for _, tool := range status.Tools {
			plugin.Tools = append(plugin.Tools, toTool(tool, status.Destinations))
		}

		plugins = append(plugins, plugin)
	}

	return plugins
}

// Tools implements service.RemoteTools.
func (r *Remote) Tools() []service.RemoteTool {
	var tools []service.RemoteTool

	for _, plugin := range r.Plugins() {
		if plugin.State == service.PluginReady {
			tools = append(tools, plugin.Tools...)
		}
	}

	return tools
}

// Invoke implements service.RemoteTools. The plugin gets the arguments, the
// correlation identifier, the settings the administrator set for the caller
// and the turn, and nothing about who asks.
func (r *Remote) Invoke(ctx context.Context, call service.RemoteInvocation) (*service.RemoteResult, error) {
	result, err := r.Supervisor.Invoke(ctx, supervisor.Call{
		Tool: call.Tool, Arguments: call.Arguments, CorrelationID: call.CorrelationID,
		Settings: call.Settings, TurnID: call.TurnID, Objects: toObjects(call.Objects),
	})
	if err != nil {
		return nil, translate(err)
	}

	out := &service.RemoteResult{Content: result.Text}
	if out.Content == "" && len(result.JSON) > 0 {
		out.Content = string(result.JSON)
	}

	for _, file := range result.Files {
		out.Files = append(out.Files, service.ProducedFile{Name: file.Name, MediaType: file.MediaType, Data: file.Content})
	}

	return out, nil
}

func translate(err error) error {
	var call *supervisor.CallError
	if !errors.As(err, &call) {
		return errors.WithStack(err)
	}

	failure := &service.RemoteFailure{IncidentID: call.IncidentID}

	switch {
	case errors.Is(err, supervisor.ErrInvalidArguments):
		failure.Kind, failure.Detail = service.RemoteInvalid, call.Message
	case errors.Is(err, supervisor.ErrRefused):
		failure.Kind, failure.Detail = service.RemoteRefused, call.Message
	case errors.Is(err, supervisor.ErrUnknownTool), errors.Is(err, supervisor.ErrUnavailable), errors.Is(err, supervisor.ErrNoJob), errors.Is(err, supervisor.ErrJobRunning):
		failure.Kind = service.RemoteUnavailable
	case errors.Is(err, supervisor.ErrCanceled):
		failure.Kind = service.RemoteCancelled
	case errors.Is(err, supervisor.ErrBudgetExceeded):
		failure.Kind = service.RemoteBudget
	case errors.Is(err, supervisor.ErrToolFailed), errors.Is(err, supervisor.ErrJobFailed):
		// The tool ran and said no: its message is meant for the model.
		failure.Kind, failure.Detail = service.RemoteFailed, call.Message
	default:
		failure.Kind = service.RemoteCrashed
	}

	return errors.WithStack(failure)
}
