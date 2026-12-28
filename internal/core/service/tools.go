package service

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/pkg/errors"

	"github.com/bornholm/lightness/internal/core/chat"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/policy"
	"github.com/bornholm/lightness/sdk/plugin/settings"
)

// Tool is a tool the model may call, and where it runs.
type Tool struct {
	Spec chat.ToolSpec  `json:"spec"`
	Side model.ToolSide `json:"side"`
	// Extension and Name are set for a tool a Web extension contributed:
	// Name is the tool as the extension calls it.
	Extension string `json:"extension,omitempty"`
	Name      string `json:"name,omitempty"`
	Blocking  bool   `json:"blocking,omitempty"`
	// Remote is set for a tool of a server plugin, and Confirm when the
	// user has to agree before each call.
	Remote  *RemoteTool `json:"remote,omitempty"`
	Confirm bool        `json:"confirm,omitempty"`

	contributed *model.ExtensionTool
	version     string
}

// ToolResult is what a server tool returns.
type ToolResult struct {
	Content string
	Status  model.ToolStatus
}

// ToolInvocation is one call of a server tool.
type ToolInvocation struct {
	Principal *Principal
	Workspace *model.Workspace
	Manifest  model.Manifest
	Call      model.ToolCallRecord
}

// ServerTool is a tool that runs on the server. Its name is also its
// identifier in the policies.
type ServerTool interface {
	Spec() chat.ToolSpec
	Invoke(ctx context.Context, invocation ToolInvocation) (ToolResult, error)
}

// WorkspaceTool is a server tool whose description, or presence, depends on
// the workspace. A tool it hides cannot be called either.
type WorkspaceTool interface {
	ServerTool
	SpecIn(ctx context.Context, principal *Principal, workspace *model.Workspace) (chat.ToolSpec, bool, error)
}

func object(properties map[string]any, required ...string) map[string]any {
	return map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}
}

func str(description string) map[string]any {
	return map[string]any{"type": "string", "description": description}
}

// coreTools are the tools of the kernel that run in the workspace sandbox.
var coreTools = []chat.ToolSpec{
	{
		Name:        "shell_exec",
		Description: shellDescription,
		Parameters:  object(map[string]any{"script": str("The script to run. The working directory persists between calls.")}, "script"),
	},
	{
		Name:        "read_file",
		Description: "Read a text file of the workspace. Reading a file is required before changing it.",
		Parameters:  object(map[string]any{"path": str("Path of the file, absolute or relative to the working directory.")}, "path"),
	},
	{
		Name:        "write_file",
		Description: "Create a file, or replace the content of a file you have read in its current version. Parent directories are created.",
		Parameters: object(map[string]any{
			"path":    str("Path of the file, absolute or relative to the working directory."),
			"content": str("The whole new content of the file."),
		}, "path", "content"),
	},
	{
		Name:        "list_dir",
		Description: "List a directory of the workspace. Listing a file does not count as reading it.",
		Parameters:  object(map[string]any{"path": str("Path of the directory. Defaults to the working directory.")}),
	},
}

// wasmHint completes the description of shell_exec for whoever may run
// WebAssembly modules.
const wasmHint = " A WebAssembly module built for WASI preview 1 and held as a file runs as a command once executable (chmod +x tool.wasm && ./tool.wasm): it sees the files of the workspace and has no network."

// moduleWriteHint tells what the refusal of a write looks like from a module.
// The shell says why it refuses to change a file a person changed since the
// agent read it. A module only gets an error code for it, and shows its own
// words, "disk I/O error" for SQLite.
const moduleWriteHint = " Such a command cannot change a file a person changed since you read it: it then fails with an input/output or permission error of its own. Read the file once (cat file > /dev/null is enough for a binary one), then run the command again."

// runsModules reports whether the shell of the principal runs the
// WebAssembly modules held as files: the policy names the wasm command, and
// nothing denies it.
func runsModules(set policy.Set, restriction policy.Restriction) bool {
	allow, deny := set.ShellCommands(restriction)

	return !slices.Contains(deny, model.WasmCommand) && (allow == nil || slices.Contains(allow, model.WasmCommand))
}

// shellDescription says what the shell is, and names the commands the role
// may run: a model that knows no list probes for one, call after call.
func (c *Conversations) shellDescription(set policy.Set, restriction policy.Restriction) string {
	if c.BaseCommands == nil {
		return shellDescription
	}

	// A list that could not be read says nothing of the policy.
	base := c.BaseCommands()
	if len(base) == 0 {
		return shellDescription
	}

	allow, deny := set.ShellCommands(restriction)

	var names []string

	for _, name := range base {
		if !slices.Contains(deny, name) && (allow == nil || slices.Contains(allow, name)) {
			names = append(names, name)
		}
	}

	if len(names) == 0 {
		return shellIntro + " No command is allowed to you, only the builtins of the shell (echo, printf, test, cd...)." + shellOutro
	}

	return shellIntro + " Its commands: " + strings.Join(names, ", ") + ", and the builtins of the shell (echo, printf, test, cd, read...). " +
		"They are small implementations built into the shell: they take the common options, not every option of GNU, and no --help nor --version; help lists them. " +
		"There is no /bin nor /proc. command -v, which and type tell whether a command, module included, would run here: command -v jq >/dev/null." + shellOutro
}

const (
	shellIntro       = "Run a shell script in the workspace sandbox and return its output and exit code. The sandbox is not a Linux system and has no network."
	shellOutro       = " Exit code 124 means the script ran out of time, 127 that a command is unknown or not allowed."
	shellDescription = "Run a shell script in the workspace sandbox and return its output and exit code. The sandbox has the usual text commands (cat, grep, sed, sort, head, wc, find...) and no network." + shellOutro
)

// moduleHint completes the description of shell_exec with the commands the
// administrator added as modules, and with the right to run a module held
// as a file.
func (c *Conversations) moduleHint(ctx context.Context, principal *Principal, workspace *model.Workspace) (string, error) {
	var hint strings.Builder

	modules, err := c.shellModules(ctx, principal, workspace, nil)
	if err != nil {
		return "", err
	}

	for i, module := range modules {
		if i == 0 {
			hint.WriteString(" It also has these commands: ")
		} else {
			hint.WriteString("; ")
		}

		hint.WriteString(module.Name)

		if module.Description != "" {
			hint.WriteString(" (" + module.Description + ")")
		}
	}

	if len(modules) > 0 {
		hint.WriteString(".")
	}

	runs := runsModules(principal.Policies, Restriction(workspace))
	if runs {
		hint.WriteString(wasmHint)
	}

	if runs || len(modules) > 0 {
		hint.WriteString(moduleWriteHint)
	}

	return hint.String(), nil
}

// shellModules returns the modules of the catalogue the shell of the
// principal offers in a workspace. commands are the commands of server
// tools, which keep their names; nil computes them.
func (c *Conversations) shellModules(ctx context.Context, principal *Principal, workspace *model.Workspace, commands []ShellCommand) ([]model.ShellModule, error) {
	if c.Modules == nil {
		return nil, nil
	}

	// Most instances have no module: nothing else is worth computing then.
	all, err := c.Modules.List(ctx)
	if err != nil || len(all) == 0 {
		return nil, err
	}

	if commands == nil {
		if commands, err = c.shellCommands(ctx, principal, workspace); err != nil {
			return nil, err
		}
	}

	reserved := make([]string, 0, len(commands))
	for _, command := range commands {
		reserved = append(reserved, command.Name)
	}

	return c.Modules.Usable(all, principal.Policies, Restriction(workspace), reserved), nil
}

// UsableModules returns the modules of the catalogue the shell of the
// principal offers in a workspace, as the session lists them.
func (c *Conversations) UsableModules(ctx context.Context, principal *Principal, workspaceID string) ([]model.ShellModule, error) {
	workspace, err := c.Workspaces.Get(ctx, principal, workspaceID)
	if err != nil {
		return nil, err
	}

	return c.shellModules(ctx, principal, workspace, nil)
}

// Tools returns the tools the principal may use in a workspace: the model
// is told about these and no other.
func (c *Conversations) Tools(ctx context.Context, principal *Principal, workspace *model.Workspace) ([]Tool, error) {
	restriction := Restriction(workspace)
	tools := make([]Tool, 0, len(coreTools)+len(c.ServerTools))

	for _, spec := range coreTools {
		if !principal.Policies.Evaluate(model.ResourceTool, spec.Name, restriction).Allowed {
			continue
		}

		// The model learns of the modules it may run, and of no other.
		if spec.Name == "shell_exec" {
			hint, err := c.moduleHint(ctx, principal, workspace)
			if err != nil {
				return nil, err
			}

			spec.Description = c.shellDescription(principal.Policies, restriction) + hint
		}

		tools = append(tools, Tool{Spec: spec, Side: model.ToolLocal})
	}

	for _, tool := range c.ServerTools {
		spec := tool.Spec()
		if !principal.Policies.Evaluate(model.ResourceTool, spec.Name, restriction).Allowed {
			continue
		}

		if contextual, ok := tool.(WorkspaceTool); ok {
			var (
				shown bool
				err   error
			)

			if spec, shown, err = contextual.SpecIn(ctx, principal, workspace); err != nil {
				return nil, err
			}
			if !shown {
				continue
			}
		}

		tools = append(tools, Tool{Spec: spec, Side: model.ToolServer})
	}

	remotes, err := c.remoteTools(ctx, principal)
	if err != nil {
		return nil, err
	}

	for _, remote := range remotes {
		// Being shown to the agent is a right of its own, apart from
		// being reachable from the shell. A tool that needs a credential
		// the user has not given is not offered.
		if remote.Unlinked || !principal.Policies.Evaluate(model.ResourceServerToolAgent, remote.Name, restriction).Allowed {
			continue
		}

		objects, usable, err := c.toolObjects(ctx, principal, workspace, remote)
		if err != nil {
			return nil, err
		}
		if !usable {
			continue
		}

		// A name is one tool: a plugin cannot take the name of a tool
		// of the kernel, or of another plugin, once dots are flattened.
		if _, taken := findTool(tools, remoteName(remote.Name)); taken {
			continue
		}

		tools = append(tools, Tool{
			Spec: chat.ToolSpec{Name: remoteName(remote.Name), Description: describeObjects(remote.Description, c.agentField(remote), objects), Parameters: remote.Input},
			Side: model.ToolServer, Remote: &remote, Confirm: remote.External(),
		})
	}

	extensions, err := c.Extensions.Active(ctx, principal.Policies, restriction)
	if err != nil {
		return nil, err
	}

	for _, extension := range extensions {
		for _, contributed := range extension.Manifest.Contributions.Tools {
			tool := Tool{
				// The identifier of an extension has no underscore, so
				// the prefix cannot be mistaken for another one.
				Spec:      chat.ToolSpec{Name: extension.ID + "_" + contributed.Name, Description: contributed.Description, Parameters: contributed.Parameters},
				Side:      model.ToolLocal,
				Extension: extension.ID, Name: contributed.Name,
				contributed: &contributed, version: extension.Version,
			}

			capability := model.CapabilityTools

			if contributed.Kind == model.ExtensionToolInteraction {
				tool.Side, tool.Blocking, capability = model.ToolInteraction, contributed.Blocking, model.CapabilityInteractions
			}

			// What was approved decides, not what the manifest asks.
			// A name already taken stays with who had it first.
			if _, taken := findTool(tools, tool.Spec.Name); !taken && slices.Contains(extension.Approved, capability) {
				tools = append(tools, tool)
			}
		}
	}

	return tools, nil
}

// remoteTools lists the tools of the server plugins, then those of the MCP
// servers. A plugin keeps its names: an MCP tool whose server has the name
// of the namespace of a plugin tool is left out.
func (c *Conversations) remoteTools(ctx context.Context, principal *Principal) ([]RemoteTool, error) {
	var tools []RemoteTool

	namespaces, instance := map[string]bool{}, map[string]bool{}

	if c.Instance != nil {
		for _, tool := range c.Instance.Tools() {
			tool.Source = SourceInstance
			namespace, _, _ := strings.Cut(tool.Name, ".")
			namespaces[namespace], instance[namespace] = true, true
			tools = append(tools, tool)
		}
	}

	if c.Remote != nil {
		for _, tool := range c.Remote.Tools() {
			if tool.Source == "" {
				tool.Source = SourcePlugin
			}

			namespace, _, _ := strings.Cut(tool.Name, ".")
			if instance[namespace] {
				// The instance has this namespace: its tools win.
				continue
			}

			namespaces[namespace], namespaces[tool.Plugin] = true, true
			tools = append(tools, tool)
		}
	}

	if c.MCP == nil {
		return tools, nil
	}

	servers, err := c.MCP.Tools(ctx, principal)
	if err != nil {
		return nil, err
	}

	for _, tool := range servers {
		if !namespaces[tool.Plugin] {
			tools = append(tools, tool)
		}
	}

	return tools, nil
}

// MCPConnectionNeeded is an MCP server whose tools the principal may use in
// a workspace once they give their own credential.
type MCPConnectionNeeded struct {
	Server string `json:"server"`
	Label  string `json:"label"`
}

// connectionsNeeded lists the servers in a personal mode that hold tools
// the principal may use, to the agent or in the shell, and for which they
// hold no credential.
func (c *Conversations) connectionsNeeded(ctx context.Context, principal *Principal, workspace *model.Workspace) ([]MCPConnectionNeeded, error) {
	remotes, err := c.remoteTools(ctx, principal)
	if err != nil {
		return nil, err
	}

	restriction := Restriction(workspace)
	needed := []MCPConnectionNeeded{}

	for _, remote := range remotes {
		if !remote.Unlinked || slices.ContainsFunc(needed, func(n MCPConnectionNeeded) bool { return n.Server == remote.Plugin }) {
			continue
		}

		if principal.Policies.Evaluate(model.ResourceServerToolAgent, remote.Name, restriction).Allowed ||
			(Shellable(remote) && principal.Policies.Evaluate(model.ResourceServerToolShell, remote.Name, restriction).Allowed) {
			label := remote.Label
			if label == "" {
				label = remote.Plugin
			}

			needed = append(needed, MCPConnectionNeeded{Server: remote.Plugin, Label: label})
		}
	}

	return needed, nil
}

// callRemote hands one call to the plugin or the MCP server of the tool. read is
// set when the model may read what the tool returns.
func (c *Conversations) callRemote(ctx context.Context, remote RemoteTool, arguments json.RawMessage, correlation, turnID string, read bool, principal *Principal, workspace *model.Workspace) (*RemoteResult, error) {
	if remote.Source == SourceInstance {
		if c.Instance == nil {
			return nil, errors.WithStack(&RemoteFailure{Kind: RemoteUnavailable})
		}

		return c.Instance.Invoke(ctx, InstanceCall{Tool: remote.Name, Arguments: arguments, Principal: principal, Workspace: workspace})
	}

	if remote.Source == SourceMCP {
		if c.MCP == nil {
			return nil, errors.WithStack(&RemoteFailure{Kind: RemoteUnavailable})
		}

		return c.MCP.Invoke(ctx, MCPCall{Tool: remote.Name, Arguments: arguments, CorrelationID: correlation, Principal: principal, Workspace: workspace})
	}

	if c.Remote == nil {
		return nil, errors.WithStack(&RemoteFailure{Kind: RemoteUnavailable})
	}

	values, err := c.pluginSettings(principal, remote.Plugin)
	if err != nil {
		return nil, err
	}

	// Read again for each call: a right withdrawn a moment ago counts.
	objects, usable, err := c.toolObjects(ctx, principal, workspace, remote)
	if err != nil {
		return nil, err
	}
	if !usable {
		return nil, errors.WithStack(&RemoteFailure{Kind: RemoteRefused, Detail: "nothing this tool works on is open to the user in this workspace"})
	}

	var uses []model.ObjectUse
	if read {
		if uses, err = c.recordUses(ctx, workspace, objects); err != nil {
			return nil, err
		}
	}

	result, err := c.Remote.Invoke(ctx, RemoteInvocation{
		Tool: remote.Name, Arguments: arguments, CorrelationID: correlation, Settings: values, TurnID: turnID, Objects: objects,
	})
	if result != nil {
		result.uses = uses
	}

	return result, err
}

// pluginSettings computes the effective settings of the principal for the
// family of a plugin, nil for a plugin that declares none.
func (c *Conversations) pluginSettings(principal *Principal, pluginID string) (json.RawMessage, error) {
	for _, plugin := range c.Remote.Plugins() {
		if plugin.ID == pluginID {
			return effectiveSettings(principal, plugin)
		}
	}

	return nil, nil
}

// effectiveSettings combines, field by field, the values of the instance and
// of the role of the principal, with the defaults of the plugin. A value of a
// role that an earlier version of the family accepted and this one does not is
// left out: the value of the instance, or the default, stands for it. Such a
// value of the instance is a RemoteFailure: it may be a ceiling, which the
// default would lift.
func effectiveSettings(principal *Principal, plugin PluginStatus) (json.RawMessage, error) {
	if plugin.Settings == nil {
		return nil, nil
	}

	instance, role := principal.Policies.PluginValues(plugin.ID)

	values, ignored, err := settings.Effective(*plugin.Settings, instance, role)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	for _, name := range ignored {
		if strings.HasPrefix(name, "instance.") {
			return nil, errors.WithStack(&RemoteFailure{
				Kind:   RemoteRefused,
				Detail: "the instance policy holds settings for this tool that its plugin no longer accepts: an administrator must save the instance policy again",
			})
		}
	}

	return values, nil
}

func findTool(tools []Tool, name string) (Tool, bool) {
	for _, tool := range tools {
		if tool.Spec.Name == name {
			return tool, true
		}
	}

	return Tool{}, false
}

func (c *Conversations) serverTool(name string) (ServerTool, bool) {
	for _, tool := range c.ServerTools {
		if tool.Spec().Name == name {
			return tool, true
		}
	}

	return nil, false
}

// SandboxConfig is the configuration of the workspace sandbox, derived from
// the effective policy. The agent and the human terminal share it.
type SandboxConfig struct {
	TimeoutMs      int `json:"timeout_ms"`
	MaxCommands    int `json:"max_commands"`
	MaxOutputBytes int `json:"max_output_bytes"`
	// MaxFileBytes is the quota of the whole sandbox filesystem, as the
	// shell names it.
	MaxFileBytes int64    `json:"max_file_bytes"`
	MaxFiles     int      `json:"max_files"`
	Allow        []string `json:"allow,omitempty"`
	Deny         []string `json:"deny,omitempty"`
	// ShellToolCalls bounds the calls of server tools one script makes.
	ShellToolCalls int `json:"shell_tool_calls,omitempty"`
}

// Sandbox returns the configuration of the sandbox for a principal.
func Sandbox(set policy.Set, restriction policy.Restriction) SandboxConfig {
	limits := set.Limits()
	allow, deny := set.ShellCommands(restriction)

	return SandboxConfig{
		TimeoutMs:      limits.ScriptTimeoutMs,
		MaxCommands:    limits.MaxCommands,
		MaxOutputBytes: limits.MaxOutputBytes,
		// Twice the workspace quota: scratch files under /tmp are not
		// published, and a script needs room to rewrite a file.
		MaxFileBytes:   2 * limits.MaxWorkspaceBytes,
		MaxFiles:       2 * limits.MaxFiles,
		Allow:          allow,
		Deny:           deny,
		ShellToolCalls: limits.ShellToolCalls,
	}
}
