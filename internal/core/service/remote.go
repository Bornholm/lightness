package service

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/pkg/errors"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/sdk/plugin/settings"
)

// Effects a server tool may declare. An effect that is not declared is not
// allowed: the tool is run under what it declared.
const (
	EffectRead     = "read"
	EffectTransmit = "transmit"
	EffectModify   = "modify_external"
)

// RemoteTool is a tool a server plugin or a remote MCP server provides.
// Its name is qualified and is its identifier in the policies.
type RemoteTool struct {
	Name string `json:"name"`
	// Plugin is the plugin or the MCP server the tool comes from, and
	// Source says which: plugin, or mcp. Empty means plugin.
	Plugin string `json:"plugin"`
	Source string `json:"source,omitempty"`
	// Label names an MCP server for people.
	Label       string         `json:"label,omitempty"`
	Description string         `json:"description"`
	Input       map[string]any `json:"input"`
	Effects     []string       `json:"effects"`
	// Destinations are the places the operator approved for the plugin.
	Destinations []string `json:"destinations"`
	// Unlinked marks a tool of an MCP server in a personal mode for which
	// the user holds no credential: it is not offered to the model, and
	// its command in the shell says where to give one.
	Unlinked bool `json:"-"`
	// ObjectType is the type of object the tool works on, empty for none.
	ObjectType string `json:"object_type,omitempty"`
	// Command makes a tool of a plugin a command of the conversation.
	Command *RemoteCommand `json:"command,omitempty"`
}

// RemoteCommand is the command of the conversation a tool of a plugin is:
// the user types "/<Name> <text>", and the text goes in the property
// Argument of the arguments.
type RemoteCommand struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Hint        string `json:"hint,omitempty"`
	Argument    string `json:"argument,omitempty"`
	// Prompt sends what the tool returns to the agent as the user's
	// message; otherwise it is shown to the user only.
	Prompt bool `json:"prompt,omitempty"`
}

// External tells whether the tool may act outside the instance: send data
// out, or change something there.
func (t RemoteTool) External() bool {
	return slices.Contains(t.Effects, EffectTransmit) || slices.Contains(t.Effects, EffectModify)
}

// ProducedFile is a file a tool returns. It goes back to the browser, which
// writes it through the mutation layer if the user wants it.
type ProducedFile struct {
	Name      string `json:"name"`
	MediaType string `json:"media_type"`
	Data      []byte `json:"data"`
}

// RemoteResult is what a plugin returns for one call.
type RemoteResult struct {
	Content string
	Files   []ProducedFile

	// uses are the objects the call was given, when a model may read its result.
	uses []model.ObjectUse
}

// RemoteFailureKind says how a call of a plugin failed.
type RemoteFailureKind string

const (
	// RemoteUnavailable and RemoteInvalid mean the plugin was not
	// reached. With the other kinds it may have started to act.
	RemoteUnavailable RemoteFailureKind = "unavailable"
	RemoteInvalid     RemoteFailureKind = "invalid_arguments"
	// RemoteRefused means the server refused the call for its settings,
	// which an administrator must fix. Detail says what.
	RemoteRefused   RemoteFailureKind = "refused"
	RemoteBudget    RemoteFailureKind = "budget_exceeded"
	RemoteCancelled RemoteFailureKind = "cancelled"
	RemoteCrashed   RemoteFailureKind = "crashed"
	// RemoteFailed means the tool ran to its end and reported an error.
	RemoteFailed RemoteFailureKind = "tool_failed"
	// RemoteReauth means the MCP server needs a credential of the user that
	// is missing or that it refused. The tool was not run.
	RemoteReauth RemoteFailureKind = "reauth_required"
)

// RemoteFailure is the error of a call that did not return a result.
type RemoteFailure struct {
	Kind       RemoteFailureKind
	IncidentID string
	// Detail is safe to show to the model: it never holds arguments.
	Detail string
}

func (e *RemoteFailure) Error() string {
	return "server tool failure: " + string(e.Kind)
}

// Reached tells whether the plugin may have started to act.
func (e *RemoteFailure) Reached() bool {
	return e.Kind != RemoteUnavailable && e.Kind != RemoteInvalid && e.Kind != RemoteReauth && e.Kind != RemoteRefused
}

// Plugin states, as the administration shows them.
const (
	PluginReady       = "ready"
	PluginUnavailable = "unavailable"
	PluginRefused     = "refused"
)

// PluginStatus is a deployed plugin as the administrator sees it. Deploying
// is the operator's: nothing here uploads a binary or names a command.
type PluginStatus struct {
	ID      string
	Version string
	SHA256  string
	State   string
	// Reason says why a plugin is not ready.
	Reason     string
	IncidentID string
	// Insecure is true when the plugin runs without the isolation the
	// supervisor is meant to apply. Development only.
	Insecure bool
	// Missing are the read-only paths the operator gave the plugin that do
	// not exist on the host, the optional ones left out.
	Missing []string
	// Absent are the optional ones that do not exist on the host.
	Absent       []AbsentPath
	Destinations []string
	Tools        []RemoteTool
	// Settings is the family of settings the plugin adds to the policies,
	// nil when it declares none.
	Settings *settings.Settings
	// Objects are the types of objects the plugin declares.
	Objects []settings.ObjectType
	// Job is the background job of the plugin, nil when it has none.
	Job *PluginJobInfo
	// Network is the access to the network the operator gave the plugin,
	// nil when it has none.
	Network *PluginNetwork
}

// AbsentPath is an optional path of a plugin that does not exist on the host.
type AbsentPath struct {
	Path string
	// Without says what its absence changes, in the words of the operator.
	Without string
}

// PluginJobInfo is the job a plugin declares.
type PluginJobInfo struct {
	Label    string
	Interval time.Duration
	// Preview tells whether the job can preview an object.
	Preview bool
}

// PluginNetwork is the access to the network of a plugin.
type PluginNetwork struct {
	// Ports are the TCP ports it may connect to.
	Ports []int
	// AllowedHosts are the internal hosts it may reach.
	AllowedHosts []string
}

// RemoteTools is the supervisor of the server plugins, as the kernel sees
// it. The loop of the agent depends on this, not on how plugins are run.
type RemoteTools interface {
	// Plugins lists every deployed plugin, usable or not.
	Plugins() []PluginStatus
	// Tools lists the tools of the plugins that are ready.
	Tools() []RemoteTool
	// Invoke runs one bounded call. It gives the plugin the arguments, the
	// effective settings of the caller and the turn, and nothing else: no
	// token, no user, no storage.
	Invoke(ctx context.Context, call RemoteInvocation) (*RemoteResult, error)
}

// RemoteInvocation is one call of a tool of a plugin.
type RemoteInvocation struct {
	Tool          string
	Arguments     json.RawMessage
	CorrelationID string
	// Settings are the effective settings of the caller for the family of
	// the plugin, a JSON object. Empty for a plugin without a family.
	Settings json.RawMessage
	// TurnID is the turn the call belongs to, empty outside a turn.
	TurnID string
	// Objects are what the caller may use of the type the tool works on.
	Objects []PluginRunObject
}

// remoteName is the name of a server tool as the model sees it: providers
// accept letters, digits, dashes and underscores only.
func remoteName(qualified string) string {
	return strings.ReplaceAll(qualified, ".", "_")
}

const (
	unknownExternal = "The state of this external action is unknown: it was interrupted or failed after it started, and it may or may not have taken effect. It was not retried. Tell the user, and do not call it again unless the user asks."
	declinedAction  = "The user declined this action. It was not run."
)

// invokeRemote runs a tool of a plugin and records its result. Whether the
// tool may be used at all was checked just before, against the policy as it
// is now.
func (c *Conversations) invokeRemote(ctx context.Context, principal *Principal, workspace *model.Workspace, turn *model.Turn, call pendingCall, tool Tool, confirmed bool) (*ToolOutcome, error) {
	remote := *tool.Remote
	// correlation stays empty until the call is handed to the plugin: a
	// refusal that never left the kernel has nothing to correlate with.
	correlation := ""

	record := func(content string, status model.ToolStatus) (*ToolOutcome, error) {
		message, replayed, err := c.appendResult(context.WithoutCancel(ctx), turn, call, content, status)
		if err != nil {
			return nil, err
		}

		return &ToolOutcome{Message: message, Replayed: replayed, Correlation: correlation}, nil
	}

	if remote.External() {
		if len(remote.Destinations) == 0 {
			return record(fmt.Sprintf("The tool %q acts outside this instance and no destination was approved for it. It was not run.", call.Call.Name), model.ToolRefused)
		}

		if !confirmed {
			return nil, errors.WithStack(&TurnError{Code: ConfirmationRequired, Message: "Cet outil agit à l'extérieur de l'instance. Confirmez l'action avant qu'elle soit lancée."})
		}
	}

	id := resultID(turn.ID, call.Assistant.Seq, call.Call.ID)

	// The call is written down before it starts. If it is asked again
	// with no result recorded, the first attempt was cut short: an
	// external action is never run twice on that account.
	err := c.Store.BeginInvocation(ctx, &model.Invocation{
		ID: id, WorkspaceID: turn.WorkspaceID, TurnID: turn.ID, Tool: remote.Name, External: remote.External(), StartedAt: c.now(),
	})
	if errors.Is(err, port.ErrConflict) && remote.External() {
		return record(unknownExternal, model.ToolUnknown)
	}

	if err != nil && !errors.Is(err, port.ErrConflict) {
		return nil, errors.WithStack(err)
	}

	arguments := json.RawMessage(call.Call.Arguments)
	if strings.TrimSpace(call.Call.Arguments) == "" {
		arguments = json.RawMessage("{}")
	}

	correlation = id

	result, err := c.callRemote(ctx, remote, arguments, id, turn.ID, true, principal, workspace)
	if err != nil {
		var failure *RemoteFailure
		if !errors.As(err, &failure) {
			failure = &RemoteFailure{Kind: RemoteCrashed}

			if ctx.Err() != nil {
				failure.Kind = RemoteCancelled
			}
		}

		switch {
		case failure.Kind == RemoteReauth:
			return record("The tool was not run: "+failure.Detail+" Tell the user.", model.ToolError)
		case failure.Kind == RemoteRefused:
			return record("The tool was not run: "+failure.Detail+". Tell the user.", model.ToolError)
		case remote.External() && failure.Reached() && failure.Kind != RemoteFailed:
			return record(unknownExternal, model.ToolUnknown)
		case failure.Kind == RemoteCancelled:
			// Stopping the turn answers the call itself.
			return nil, errors.WithStack(context.Canceled)
		case failure.Kind == RemoteFailed:
			return record("The tool reported an error: "+failure.Detail, model.ToolError)
		case failure.Kind == RemoteInvalid:
			return record("The arguments were refused before the tool ran: "+failure.Detail, model.ToolError)
		case failure.IncidentID != "":
			return record("The tool is unavailable (incident "+failure.IncidentID+"). Nothing was written. Do not retry it now.", model.ToolError)
		default:
			return record("The tool is unavailable. Nothing was written.", model.ToolError)
		}
	}

	// A stop may have landed while the tool ran: a late result is dropped.
	if current, err := c.Store.GetTurn(ctx, turn.WorkspaceID, turn.ID); err != nil || !current.Status.Open() {
		return nil, errors.WithStack(&TurnError{Code: TurnNotRunning, Message: "Ce tour n'est plus en cours. Le résultat n'a pas été enregistré."})
	}

	content := result.Content
	for _, file := range result.Files {
		content += fmt.Sprintf("\n[The tool produced the file %q (%s, %d bytes). It was offered to the user, who decides whether to save it in the workspace.]", file.Name, file.MediaType, len(file.Data))
	}

	outcome, err := record(strings.TrimSpace(content), model.ToolOK)
	if err != nil {
		return nil, err
	}

	// The files go to the tab that asked, once: a replay has none.
	if !outcome.Replayed {
		outcome.Files = result.Files
	}

	return outcome, nil
}

// DeclineServerTool records that the user refused an action that needed a
// confirmation. The tool is not run.
func (c *Conversations) DeclineServerTool(ctx context.Context, principal *Principal, workspaceID, turnID, callID string) (*ToolOutcome, error) {
	_, turn, call, outcome, err := c.resolveCall(ctx, principal, workspaceID, turnID, callID, model.ToolServer)
	if err != nil || outcome != nil {
		return outcome, err
	}

	message, replayed, err := c.appendResult(ctx, turn, call, declinedAction, model.ToolRefused)
	if err != nil {
		return nil, err
	}

	return &ToolOutcome{Message: message, Replayed: replayed}, nil
}
