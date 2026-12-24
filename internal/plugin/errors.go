package plugin

import (
	"fmt"

	"github.com/pkg/errors"
)

// The kinds of failure of a call. Every error Invoke returns is a *CallError
// whose Kind is one of these, so callers test them with errors.Is.
var (
	// ErrUnknownTool means no ready or known plugin declares the tool. The
	// tools of a refused plugin are unknown.
	ErrUnknownTool = errors.New("unknown tool")
	// ErrUnavailable means the plugin of the tool is not running and could
	// not be started again.
	ErrUnavailable = errors.New("plugin unavailable")
	// ErrInvalidArguments means the arguments do not match the input schema
	// of the tool. The plugin was not reached.
	ErrInvalidArguments = errors.New("invalid arguments")
	// ErrBudgetExceeded means the call went beyond the time or size budget
	// the tool declared.
	ErrBudgetExceeded = errors.New("budget exceeded")
	// ErrCanceled means the caller canceled the call. A result arriving
	// afterwards is thrown away.
	ErrCanceled = errors.New("call canceled")
	// ErrCrashed means the plugin died or broke its connection during the
	// call. The call is not replayed.
	ErrCrashed = errors.New("plugin crashed")
	// ErrInvalidOutput means the plugin answered something that does not
	// match the output schema or the rules on produced files.
	ErrInvalidOutput = errors.New("invalid output")
	// ErrToolFailed means the tool reported its own failure. Message holds
	// what the tool said, meant for the model.
	ErrToolFailed = errors.New("tool failed")
	// ErrRefused means the supervisor refused the call before reaching the
	// plugin, for a reason Message gives an administrator to fix.
	ErrRefused = errors.New("call refused")
	// ErrNoJob means no known plugin of that name declares a job.
	ErrNoJob = errors.New("no such job")
	// ErrJobRunning means the job of the plugin is already running.
	ErrJobRunning = errors.New("job already running")
	// ErrJobFailed means the job reported its own failure.
	ErrJobFailed = errors.New("job failed")
)

// CallError is the failure of a call.
type CallError struct {
	// Kind is one of the Err* values of this package.
	Kind error
	// Plugin and Tool locate the call. Plugin is empty for an unknown tool,
	// and Tool for a run of the job.
	Plugin string
	Tool   string
	// Message details the failure. It never holds the arguments or the
	// content of the call, but it may quote the plugin's own error message
	// for ErrToolFailed, and the schema violation for ErrInvalidArguments.
	Message string
	// IncidentID is set for ErrCrashed: the identifier logged with the
	// incident, to give to an operator.
	IncidentID string
	// ExternalEffect tells that the tool declares a transmit or
	// modify_external effect. Combined with ExternalStateUnknown, the caller
	// shows that the state of the external action is unknown.
	ExternalEffect bool

	// unanswered is set when the call reached the plugin and ended without
	// its answer.
	unanswered bool
}

func (e *CallError) Error() string {
	msg := fmt.Sprintf("plugin tool %s: %s", e.Tool, e.Kind)
	if e.Tool == "" {
		msg = fmt.Sprintf("job of the plugin %s: %s", e.Plugin, e.Kind)
	}
	if e.Message != "" {
		msg += ": " + e.Message
	}
	if e.IncidentID != "" {
		msg += " (incident " + e.IncidentID + ")"
	}

	return msg
}

// Unwrap returns the kind, so that errors.Is(err, ErrCrashed) works.
func (e *CallError) Unwrap() error {
	return e.Kind
}

// ExternalStateUnknown tells that the tool may have acted outside of the
// server and the call ended without an answer: the external action may or may
// not have happened, and nothing will replay it. It holds for a crash, a
// cancellation and a timeout of a tool with an external effect.
func (e *CallError) ExternalStateUnknown() bool {
	return e.ExternalEffect && e.unanswered
}
