package service

import (
	"context"

	"github.com/bornholm/lightness/internal/core/chat"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/policy"
)

// Tool is a tool the model may call, and where it runs.
type Tool struct {
	Spec chat.ToolSpec  `json:"spec"`
	Side model.ToolSide `json:"side"`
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

// Tools returns the tools the principal may use in a workspace: the model
// is told about these and no other.
func (c *Conversations) Tools(principal *Principal, workspace *model.Workspace) []Tool {
	restriction := Restriction(workspace)
	tools := make([]Tool, 0, len(coreTools)+len(c.ServerTools))

	for _, spec := range coreTools {
		if principal.Policies.Evaluate(model.ResourceTool, spec.Name, restriction).Allowed {
			tools = append(tools, Tool{Spec: spec, Side: model.ToolLocal})
		}
	}

	for _, tool := range c.ServerTools {
		spec := tool.Spec()
		if principal.Policies.Evaluate(model.ResourceTool, spec.Name, restriction).Allowed {
			tools = append(tools, Tool{Spec: spec, Side: model.ToolServer})
		}
	}

	return tools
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
		MaxFileBytes: 2 * limits.MaxWorkspaceBytes,
		MaxFiles:     2 * limits.MaxFiles,
		Allow:        allow,
		Deny:         deny,
	}
}
