// Package policy computes effective rights from the published policies.
//
// The order never changes: an instance interdiction, then a role
// interdiction, then the role's allow list, then the restriction of the
// workspace template. A template can narrow what the role grants. It cannot
// add to it.
package policy

import (
	"fmt"
	"slices"

	"github.com/bornholm/lightness/internal/core/model"
)

// Set is what applies to one person at one moment: the published instance
// policy and the published policy of their role. Either can be nil.
type Set struct {
	Instance *model.Policy
	Role     *model.Policy
}

// Restriction narrows a kind of resource to a list of identifiers. It comes
// from a workspace template.
type Restriction map[model.ResourceKind][]string

// Evaluate decides whether the resource id of the given kind is usable.
func (s Set) Evaluate(kind model.ResourceKind, id string, restriction Restriction) model.Decision {
	if s.Instance != nil && model.Listed(kind, s.Instance.Document.Rule(kind).Deny, id) {
		return model.Decision{Reason: model.DecisionInstanceDeny, Rule: ref(s.Instance)}
	}

	if s.Role == nil {
		return model.Decision{Reason: model.DecisionNoRole}
	}

	rule := s.Role.Document.Rule(kind)

	if model.Listed(kind, rule.Deny, id) {
		return model.Decision{Reason: model.DecisionRoleDeny, Rule: ref(s.Role)}
	}

	wildcard := slices.Contains(rule.Allow, model.Wildcard) && !model.Reserved(kind, id)
	if !model.Listed(kind, rule.Allow, id) && !wildcard && !model.LinkGranted(kind, rule.Allow, id) {
		return model.Decision{Reason: model.DecisionRoleNotAllowed, Rule: ref(s.Role)}
	}

	if allowed, restricted := restriction[kind]; restricted && !slices.Contains(allowed, id) && !model.LinkGranted(kind, allowed, id) {
		return model.Decision{Reason: model.DecisionTemplateRestricted}
	}

	return model.Decision{Allowed: true, Reason: model.DecisionAllowed, Rule: ref(s.Role)}
}

// Filter keeps the identifiers the set allows, in their original order.
func (s Set) Filter(kind model.ResourceKind, ids []string, restriction Restriction) []string {
	allowed := make([]string, 0, len(ids))
	for _, id := range ids {
		if s.Evaluate(kind, id, restriction).Allowed {
			allowed = append(allowed, id)
		}
	}

	return allowed
}

// PluginValues returns the values the instance and the role set for the
// family of settings of a plugin. Either may be nil.
func (s Set) PluginValues(pluginID string) (instance, role model.PluginValues) {
	if s.Instance != nil {
		instance = s.Instance.Document.Plugins[pluginID]
	}

	if s.Role != nil {
		role = s.Role.Document.Plugins[pluginID]
	}

	return instance, role
}

// Limits returns the effective execution limits: the role's values where it
// sets them, the defaults elsewhere, each capped by the instance.
func (s Set) Limits() model.Limits {
	limits := model.DefaultLimits()

	if s.Role != nil {
		limits = overlay(limits, s.Role.Document.Limits)
	}

	if s.Instance != nil {
		limits = capTo(limits, s.Instance.Document.Limits)
	}

	return limits
}

func overlay(base, over model.Limits) model.Limits {
	if over.ScriptTimeoutMs > 0 {
		base.ScriptTimeoutMs = over.ScriptTimeoutMs
	}
	if over.MaxCommands > 0 {
		base.MaxCommands = over.MaxCommands
	}
	if over.MaxOutputBytes > 0 {
		base.MaxOutputBytes = over.MaxOutputBytes
	}
	if over.MaxFileBytes > 0 {
		base.MaxFileBytes = over.MaxFileBytes
	}
	if over.MaxFiles > 0 {
		base.MaxFiles = over.MaxFiles
	}
	if over.MaxWorkspaceBytes > 0 {
		base.MaxWorkspaceBytes = over.MaxWorkspaceBytes
	}
	if over.ShellToolCalls > 0 {
		base.ShellToolCalls = over.ShellToolCalls
	}
	if over.ShareDays > 0 {
		base.ShareDays = over.ShareDays
	}

	return base
}

func capTo(limits, ceiling model.Limits) model.Limits {
	limits.ScriptTimeoutMs = capValue(limits.ScriptTimeoutMs, ceiling.ScriptTimeoutMs)
	limits.MaxCommands = capValue(limits.MaxCommands, ceiling.MaxCommands)
	limits.MaxOutputBytes = capValue(limits.MaxOutputBytes, ceiling.MaxOutputBytes)
	limits.MaxFileBytes = capValue(limits.MaxFileBytes, ceiling.MaxFileBytes)
	limits.MaxFiles = capValue(limits.MaxFiles, ceiling.MaxFiles)
	limits.MaxWorkspaceBytes = capValue(limits.MaxWorkspaceBytes, ceiling.MaxWorkspaceBytes)
	limits.ShellToolCalls = capValue(limits.ShellToolCalls, ceiling.ShellToolCalls)
	limits.ShareDays = capValue(limits.ShareDays, ceiling.ShareDays)

	return limits
}

func capValue[T int | int64](value, ceiling T) T {
	if ceiling > 0 && value > ceiling {
		return ceiling
	}

	return value
}

func ref(p *model.Policy) string {
	if p.Scope == model.ScopeInstance {
		return fmt.Sprintf("instance@%d", p.Version)
	}

	return fmt.Sprintf("role:%s@%d", p.Role, p.Version)
}

// NoCommand is the entry of an allow list that matches no command. The
// shell reads an empty allow list as "everything", so a role that allows
// nothing needs an entry that names nothing.
const NoCommand = "\x00none"

// ShellCommands returns the allow and deny lists the shell applies. An empty
// allow list means every command but the denied ones.
func (s Set) ShellCommands(restriction Restriction) (allow, deny []string) {
	if s.Instance != nil {
		deny = append(deny, s.Instance.Document.ShellCommands.Deny...)
	}

	if s.Role == nil {
		return []string{NoCommand}, deny
	}

	rule := s.Role.Document.ShellCommands
	deny = append(deny, rule.Deny...)

	// Running a module held as a file is a right a role gets by name. The
	// wildcard does not grant it, and neither does a template.
	if !slices.Contains(rule.Allow, model.WasmCommand) {
		deny = append(deny, model.WasmCommand)
	}

	restricted, narrowed := restriction[model.ResourceShellCommand]

	switch {
	case slices.Contains(rule.Allow, model.Wildcard) && !narrowed:
		return nil, deny
	case slices.Contains(rule.Allow, model.Wildcard):
		allow = slices.Clone(restricted)
	default:
		for _, name := range rule.Allow {
			if !narrowed || slices.Contains(restricted, name) {
				allow = append(allow, name)
			}
		}
	}

	if len(allow) == 0 {
		allow = []string{NoCommand}
	}

	return allow, deny
}
