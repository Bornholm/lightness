package model

import (
	"encoding/json"
	"strings"
	"time"
)

// PolicyScope tells what a policy document applies to.
type PolicyScope string

const (
	// ScopeInstance applies to everybody. It can only forbid and cap.
	ScopeInstance PolicyScope = "instance"
	// ScopeRole applies to the holders of one role. It grants, within what
	// the instance leaves open.
	ScopeRole PolicyScope = "role"
)

// ResourceKind names a family of things a policy rules on.
type ResourceKind string

const (
	ResourceModel           ResourceKind = "model"
	ResourceStorage         ResourceKind = "storage"
	ResourceTool            ResourceKind = "tool"
	ResourceShellCommand    ResourceKind = "shell_command"
	ResourceExtension       ResourceKind = "extension"
	ResourceServerToolAgent ResourceKind = "server_tool_agent"
	ResourceServerToolShell ResourceKind = "server_tool_shell"
	ResourceTemplate        ResourceKind = "template"
	// ResourceCollection is a collection of files the extensions read.
	ResourceCollection ResourceKind = "collection"
	// ResourceShare is the right to make a public link, by ShareKind. No
	// template names it: ValidResourceKind leaves it out.
	ResourceShare ResourceKind = "share"
)

// objectKind starts the families of the objects of the plugins.
const objectKind = "object:"

// ObjectKind is the family of a type of object a plugin declares.
func ObjectKind(pluginID, objectType string) ResourceKind {
	return ResourceKind(objectKind + ObjectKey(pluginID, objectType))
}

// ObjectKey is the key of a type of object in PolicyDocument.Objects.
func ObjectKey(pluginID, objectType string) string { return pluginID + "/" + objectType }

// RetiredKnowledge is the family of the knowledge bases, removed in 0.20.
// A definition that still names it loads without it.
const RetiredKnowledge ResourceKind = "knowledge"

// CoreTools are the tools of the kernel, present on every instance.
var CoreTools = []string{"shell_exec", "read_file", "write_file", "list_dir", "load_skill"}

// ValidResourceKind tells whether kind is one of the known families.
func ValidResourceKind(kind ResourceKind) bool {
	switch kind {
	case ResourceModel, ResourceStorage, ResourceTool, ResourceShellCommand, ResourceExtension,
		ResourceServerToolAgent, ResourceServerToolShell, ResourceTemplate, ResourceCollection:
		return true
	default:
		return false
	}
}

// Wildcard in an allow list grants every resource of the kind, except the
// reserved identifiers, which a policy must name.
const Wildcard = "*"

// PersonalStorages is the reserved identifier, in the storages family, of
// the right to use one's own storage locations. A wildcard does not grant
// it: roles that allowed every location before personal locations existed
// do not get them silently.
const PersonalStorages = "@personal"

// PersonalObjects is the reserved identifier, in the family of a type of
// object, of the right to create one's own. A wildcard does not grant it.
const PersonalObjects = "@personal"

// WasmCommand is the reserved identifier, in the shell commands family, of
// the right to run a WebAssembly module held as a file of the workspace. A
// wildcard does not grant it: it runs code nobody reviewed, so a role gets
// it by name.
const WasmCommand = "wasm"

// Reserved reports whether an identifier stands for a right rather than for
// one resource, so that a wildcard does not cover it.
func Reserved(kind ResourceKind, id string) bool {
	if strings.HasPrefix(string(kind), objectKind) {
		return id == PersonalObjects
	}

	switch kind {
	case ResourceStorage:
		return id == PersonalStorages
	case ResourceShellCommand:
		return id == WasmCommand
	default:
		return false
	}
}

// Covers reports whether an entry of a policy list names the resource id.
// An entry names one identifier. In the models family, "<provider>/*" also
// names every model the provider discovers.
func Covers(kind ResourceKind, entry, id string) bool {
	if entry == id {
		return true
	}

	if kind != ResourceModel {
		return false
	}

	prefix, all := strings.CutSuffix(entry, DiscoveredAll)

	return all && strings.HasSuffix(prefix, DiscoveredSeparator) && len(prefix) > 1 && strings.HasPrefix(id, prefix)
}

// LinkGranted reports whether a list that grants models lets a user link
// their account to the provider of the link entry id: it does as soon as it
// names one model the provider discovers. Without this, a list of named
// models would leave no way to get the token that lists them.
func LinkGranted(kind ResourceKind, list []string, id string) bool {
	prefix, link := strings.CutSuffix(id, DiscoveredLink)
	if kind != ResourceModel || !link || !strings.HasSuffix(prefix, DiscoveredSeparator) || len(prefix) < 2 {
		return false
	}

	for _, entry := range list {
		if strings.HasPrefix(entry, prefix) {
			return true
		}
	}

	return false
}

// Listed reports whether a policy list names the resource id.
func Listed(kind ResourceKind, list []string, id string) bool {
	for _, entry := range list {
		if Covers(kind, entry, id) {
			return true
		}
	}

	return false
}

// ListRule is an allow list and a deny list of resource identifiers. Deny
// always wins. In an instance policy only Deny is read.
type ListRule struct {
	Allow []string `json:"allow,omitempty"`
	Deny  []string `json:"deny,omitempty"`
}

// Limits bounds what a script and a workspace may use. A zero field means
// "not set here": the role inherits the default, the instance sets no cap.
type Limits struct {
	ScriptTimeoutMs   int   `json:"script_timeout_ms,omitempty"`
	MaxCommands       int   `json:"max_commands,omitempty"`
	MaxOutputBytes    int   `json:"max_output_bytes,omitempty"`
	MaxFileBytes      int64 `json:"max_file_bytes,omitempty"`
	MaxFiles          int   `json:"max_files,omitempty"`
	MaxWorkspaceBytes int64 `json:"max_workspace_bytes,omitempty"`
	// ShellToolCalls bounds the calls of server tools one script makes.
	ShellToolCalls int `json:"shell_tool_calls,omitempty"`
	// ShareDays is the longest a public link may last, in days.
	ShareDays int `json:"share_days,omitempty"`
}

// DefaultLimits are the values proposed when neither the role nor the
// instance says anything. The 10 seconds come from the prototype.
func DefaultLimits() Limits {
	return Limits{
		ScriptTimeoutMs:   10_000,
		MaxCommands:       1_000,
		MaxOutputBytes:    256 << 10,
		MaxFileBytes:      16 << 20,
		MaxFiles:          5_000,
		MaxWorkspaceBytes: 256 << 20,
		ShellToolCalls:    20,
		ShareDays:         30,
	}
}

// PolicyDocument is the content of one policy version.
type PolicyDocument struct {
	Models           ListRule `json:"models"`
	Storages         ListRule `json:"storages"`
	Tools            ListRule `json:"tools"`
	ShellCommands    ListRule `json:"shell_commands"`
	Extensions       ListRule `json:"extensions"`
	ServerToolsAgent ListRule `json:"server_tools_agent"`
	ServerToolsShell ListRule `json:"server_tools_shell"`
	Templates        ListRule `json:"templates"`
	Collections      ListRule `json:"collections"`
	// Shares grants public links. It is empty in the policies written before
	// they existed: nobody gets them without a decision.
	Shares ListRule `json:"shares"`
	Limits Limits   `json:"limits"`
	// Plugins holds the values of the families of settings the plugins
	// declare, by plugin identifier. A plugin left out takes its defaults.
	Plugins map[string]PluginValues `json:"plugins,omitempty"`
	// Objects holds the rule of each type of object the plugins declare, by
	// ObjectKey.
	Objects map[string]*ListRule `json:"objects,omitempty"`
}

// PluginValues are the values set for the family of one plugin, by field
// name, each the JSON encoding of the value. A field left out is not set at
// this level.
type PluginValues map[string]json.RawMessage

// Rule returns the list rule of a resource kind.
func (d PolicyDocument) Rule(kind ResourceKind) ListRule {
	if key, ok := strings.CutPrefix(string(kind), objectKind); ok {
		if rule := d.Objects[key]; rule != nil {
			return *rule
		}

		return ListRule{}
	}

	switch kind {
	case ResourceModel:
		return d.Models
	case ResourceStorage:
		return d.Storages
	case ResourceTool:
		return d.Tools
	case ResourceShellCommand:
		return d.ShellCommands
	case ResourceExtension:
		return d.Extensions
	case ResourceServerToolAgent:
		return d.ServerToolsAgent
	case ResourceServerToolShell:
		return d.ServerToolsShell
	case ResourceTemplate:
		return d.Templates
	case ResourceCollection:
		return d.Collections
	case ResourceShare:
		return d.Shares
	default:
		return ListRule{}
	}
}

// Policy is one version of a policy document, for the instance or a role.
type Policy struct {
	ID          string         `gorm:"primaryKey"`
	Scope       PolicyScope    `gorm:"uniqueIndex:idx_policies_version;not null"`
	Role        string         `gorm:"uniqueIndex:idx_policies_version"`
	Version     int            `gorm:"uniqueIndex:idx_policies_version;not null"`
	Status      RuleSetStatus  `gorm:"index;not null"`
	Document    PolicyDocument `gorm:"serializer:json"`
	UpdatedAt   time.Time
	PublishedAt *time.Time
	PublishedBy string
}

// DecisionReason is a stable code explaining an authorization decision. The
// interface turns it into a sentence; it never carries configuration.
type DecisionReason string

const (
	DecisionAllowed            DecisionReason = "allowed"
	DecisionInstanceDeny       DecisionReason = "instance_deny"
	DecisionRoleDeny           DecisionReason = "role_deny"
	DecisionRoleNotAllowed     DecisionReason = "role_not_allowed"
	DecisionTemplateRestricted DecisionReason = "template_restricted"
	DecisionNoRole             DecisionReason = "no_role"
)

// Decision is the outcome of evaluating the policies for one resource.
type Decision struct {
	Allowed bool           `json:"allowed"`
	Reason  DecisionReason `json:"reason"`
	// Rule points at the policy that decided, as "instance@3" or
	// "role:analyst@7", so an administrator can find it.
	Rule string `json:"rule,omitempty"`
}
