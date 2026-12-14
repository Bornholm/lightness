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
		Description: "Run a shell script in the workspace sandbox and return its output and exit code. The sandbox has the usual text commands (cat, grep, sed, sort, head, wc, find...) and no network. Exit code 124 means the script ran out of time, 127 that a command is unknown or not allowed.",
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

// runsModules reports whether the shell of the principal runs the
// WebAssembly modules held as files: the policy names the wasm command, and
// nothing denies it.
func runsModules(set policy.Set, restriction policy.Restriction) bool {
	allow, deny := set.ShellCommands(restriction)

	return !slices.Contains(deny, model.WasmCommand) && (allow == nil || slices.Contains(allow, model.WasmCommand))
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

		// The model learns it may run modules only when it may.
		if spec.Name == "shell_exec" && runsModules(principal.Policies, restriction) {
			spec.Description += wasmHint
		}

		tools = append(tools, Tool{Spec: spec, Side: model.ToolLocal})
	}

	for _, tool := range c.ServerTools {
		spec := tool.Spec()
		if principal.Policies.Evaluate(model.ResourceTool, spec.Name, restriction).Allowed {
			tools = append(tools, Tool{Spec: spec, Side: model.ToolServer})
		}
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

		// A name is one tool: a plugin cannot take the name of a tool
		// of the kernel, or of another plugin, once dots are flattened.
		if _, taken := findTool(tools, remoteName(remote.Name)); taken {
			continue
		}

		tools = append(tools, Tool{
			Spec: chat.ToolSpec{Name: remoteName(remote.Name), Description: remote.Description, Parameters: remote.Input},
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

	namespaces := map[string]bool{}

	if c.Remote != nil {
		for _, tool := range c.Remote.Tools() {
			if tool.Source == "" {
				tool.Source = SourcePlugin
			}

			namespace, _, _ := strings.Cut(tool.Name, ".")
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

// callRemote hands one call to the plugin or the MCP server of the tool.
func (c *Conversations) callRemote(ctx context.Context, remote RemoteTool, arguments json.RawMessage, correlation string, principal *Principal, workspace *model.Workspace) (*RemoteResult, error) {
	if remote.Source == SourceMCP {
		if c.MCP == nil {
			return nil, errors.WithStack(&RemoteFailure{Kind: RemoteUnavailable})
		}

		return c.MCP.Invoke(ctx, MCPCall{Tool: remote.Name, Arguments: arguments, CorrelationID: correlation, Principal: principal, Workspace: workspace})
	}

	if c.Remote == nil {
		return nil, errors.WithStack(&RemoteFailure{Kind: RemoteUnavailable})
	}

	return c.Remote.Invoke(ctx, remote.Name, arguments, correlation)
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
