package policy

import (
	"slices"
	"testing"

	"github.com/bornholm/lightness/internal/core/model"
)

func set(instance, role model.PolicyDocument) Set {
	return Set{
		Instance: &model.Policy{Scope: model.ScopeInstance, Version: 3, Document: instance},
		Role:     &model.Policy{Scope: model.ScopeRole, Role: "analyst", Version: 7, Document: role},
	}
}

func TestEvaluate_InstanceDenyBeatsRoleAllow(t *testing.T) {
	s := set(
		model.PolicyDocument{Models: model.ListRule{Deny: []string{"m3"}}},
		model.PolicyDocument{Models: model.ListRule{Allow: []string{model.Wildcard}}},
	)

	got := s.Evaluate(model.ResourceModel, "m3", nil)
	if got.Allowed || got.Reason != model.DecisionInstanceDeny || got.Rule != "instance@3" {
		t.Errorf("unexpected decision: %+v", got)
	}

	if got := s.Evaluate(model.ResourceModel, "m1", nil); !got.Allowed {
		t.Errorf("m1 should be allowed by the wildcard: %+v", got)
	}
}

func TestEvaluate_RoleDenyBeatsRoleAllow(t *testing.T) {
	s := set(model.PolicyDocument{}, model.PolicyDocument{
		Tools: model.ListRule{Allow: []string{"write_file"}, Deny: []string{"write_file"}},
	})

	got := s.Evaluate(model.ResourceTool, "write_file", nil)
	if got.Allowed || got.Reason != model.DecisionRoleDeny || got.Rule != "role:analyst@7" {
		t.Errorf("unexpected decision: %+v", got)
	}
}

func TestEvaluate_NotListedIsRefused(t *testing.T) {
	s := set(model.PolicyDocument{}, model.PolicyDocument{
		Models: model.ListRule{Allow: []string{"m1", "m2"}},
	})

	if got := s.Evaluate(model.ResourceModel, "m3", nil); got.Allowed || got.Reason != model.DecisionRoleNotAllowed {
		t.Errorf("unexpected decision: %+v", got)
	}

	if got := s.Filter(model.ResourceModel, []string{"m3", "m2", "m1"}, nil); len(got) != 2 || got[0] != "m2" || got[1] != "m1" {
		t.Errorf("unexpected filter result: %v", got)
	}
}

func TestEvaluate_TemplateCanOnlyRestrict(t *testing.T) {
	s := set(model.PolicyDocument{}, model.PolicyDocument{
		Tools: model.ListRule{Allow: []string{"read_file", "write_file"}},
	})

	restriction := Restriction{model.ResourceTool: {"read_file", "shell_exec"}}

	if got := s.Evaluate(model.ResourceTool, "read_file", restriction); !got.Allowed {
		t.Errorf("read_file is granted by both: %+v", got)
	}

	if got := s.Evaluate(model.ResourceTool, "write_file", restriction); got.Allowed || got.Reason != model.DecisionTemplateRestricted {
		t.Errorf("the template should restrict write_file: %+v", got)
	}

	// The template names shell_exec, but the role does not grant it.
	if got := s.Evaluate(model.ResourceTool, "shell_exec", restriction); got.Allowed {
		t.Errorf("a template must not widen the role: %+v", got)
	}
}

func TestEvaluate_NoRolePolicyRefuses(t *testing.T) {
	s := Set{}

	if got := s.Evaluate(model.ResourceModel, "m1", nil); got.Allowed || got.Reason != model.DecisionNoRole {
		t.Errorf("unexpected decision: %+v", got)
	}
}

func TestLimits_RoleOverridesDefaultAndInstanceCaps(t *testing.T) {
	s := set(
		model.PolicyDocument{Limits: model.Limits{ScriptTimeoutMs: 5_000}},
		model.PolicyDocument{Limits: model.Limits{ScriptTimeoutMs: 30_000, MaxCommands: 50}},
	)

	got := s.Limits()
	if got.ScriptTimeoutMs != 5_000 {
		t.Errorf("the instance cap should apply, got %d", got.ScriptTimeoutMs)
	}
	if got.MaxCommands != 50 {
		t.Errorf("the role value should apply, got %d", got.MaxCommands)
	}
	if got.MaxFiles != model.DefaultLimits().MaxFiles {
		t.Errorf("the default should apply, got %d", got.MaxFiles)
	}
}

// The right to personal storage locations must be named: a role that allowed
// every location before they existed does not get them.
func TestEvaluate_PersonalStoragesNeedTheirName(t *testing.T) {
	wildcard := set(model.PolicyDocument{}, model.PolicyDocument{Storages: model.ListRule{Allow: []string{model.Wildcard}}})

	if got := wildcard.Evaluate(model.ResourceStorage, model.PersonalStorages, nil); got.Allowed || got.Reason != model.DecisionRoleNotAllowed {
		t.Errorf("the wildcard granted personal locations: %+v", got)
	}

	if got := wildcard.Evaluate(model.ResourceStorage, "some-location", nil); !got.Allowed {
		t.Errorf("the wildcard no longer grants a location: %+v", got)
	}

	named := set(model.PolicyDocument{}, model.PolicyDocument{Storages: model.ListRule{Allow: []string{model.PersonalStorages}}})
	if got := named.Evaluate(model.ResourceStorage, model.PersonalStorages, nil); !got.Allowed {
		t.Errorf("the named right is refused: %+v", got)
	}

	denied := set(
		model.PolicyDocument{Storages: model.ListRule{Deny: []string{model.PersonalStorages}}},
		model.PolicyDocument{Storages: model.ListRule{Allow: []string{model.PersonalStorages}}},
	)
	if got := denied.Evaluate(model.ResourceStorage, model.PersonalStorages, nil); got.Allowed || got.Reason != model.DecisionInstanceDeny {
		t.Errorf("the instance does not forbid personal locations: %+v", got)
	}
}

func TestEvaluate_PersonalKnowledgeNeedsItsName(t *testing.T) {
	wildcard := set(model.PolicyDocument{}, model.PolicyDocument{Knowledge: model.ListRule{Allow: []string{model.Wildcard}}})

	if got := wildcard.Evaluate(model.ResourceKnowledge, model.PersonalKnowledge, nil); got.Allowed || got.Reason != model.DecisionRoleNotAllowed {
		t.Errorf("the wildcard granted personal bases: %+v", got)
	}

	if got := wildcard.Evaluate(model.ResourceKnowledge, "some-base", nil); !got.Allowed {
		t.Errorf("the wildcard does not grant a base: %+v", got)
	}

	named := set(model.PolicyDocument{}, model.PolicyDocument{Knowledge: model.ListRule{Allow: []string{model.PersonalKnowledge}}})
	if got := named.Evaluate(model.ResourceKnowledge, model.PersonalKnowledge, nil); !got.Allowed {
		t.Errorf("the named right is refused: %+v", got)
	}

	// The reserved name of a family is no right in another one.
	if got := named.Evaluate(model.ResourceStorage, model.PersonalStorages, nil); got.Allowed {
		t.Errorf("personal bases granted personal locations: %+v", got)
	}
}

// In the models family a policy names every model a provider discovers with
// "<provider>/*". The pattern means nothing in the other families.
func TestEvaluate_DiscoveredModels(t *testing.T) {
	role := func(allow, deny []string) Set {
		return set(model.PolicyDocument{Models: model.ListRule{Deny: []string{"p1/banni", "p3/*"}}},
			model.PolicyDocument{Models: model.ListRule{Allow: allow, Deny: deny}, Tools: model.ListRule{Allow: []string{"p1/*"}}})
	}

	cases := []struct {
		name        string
		allow, deny []string
		id          string
		restriction Restriction
		want        bool
	}{
		{"whole provider", []string{"p1/*"}, nil, "p1/org/modele", nil, true},
		{"another provider", []string{"p1/*"}, nil, "p2/modele", nil, false},
		{"a provider whose identifier starts the same", []string{"p1/*"}, nil, "p10/modele", nil, false},
		{"one model by name", []string{"p1/a"}, nil, "p1/a", nil, true},
		{"another model of the provider", []string{"p1/a"}, nil, "p1/b", nil, false},
		{"role deny by name", []string{"p1/*"}, []string{"p1/a"}, "p1/a", nil, false},
		{"role deny of a provider", []string{"*"}, []string{"p1/*"}, "p1/a", nil, false},
		{"instance deny by name", []string{"p1/*"}, nil, "p1/banni", nil, false},
		{"instance deny of a provider", []string{"*"}, nil, "p3/a", nil, false},
		{"wildcard", []string{"*"}, nil, "p1/a", nil, true},
		{"link entry with the provider", []string{"p1/*"}, nil, "p1/@link", nil, true},
		{"link entry with one named model", []string{"p1/a"}, nil, "p1/@link", nil, true},
		{"link entry of another provider", []string{"p1/a"}, nil, "p2/@link", nil, false},
		{"link entry of a denied provider", []string{"*"}, []string{"p1/*"}, "p1/@link", nil, false},
		{"a bare pattern grants nothing", []string{"/*"}, nil, "/a", nil, false},
		{"template names the model", []string{"p1/*"}, nil, "p1/a", Restriction{model.ResourceModel: {"p1/a"}}, true},
		{"template names another model", []string{"p1/*"}, nil, "p1/b", Restriction{model.ResourceModel: {"p1/a"}}, false},
		{"link entry under a template of the provider", []string{"p1/*"}, nil, "p1/@link", Restriction{model.ResourceModel: {"p1/a"}}, true},
	}

	for _, c := range cases {
		if got := role(c.allow, c.deny).Evaluate(model.ResourceModel, c.id, c.restriction); got.Allowed != c.want {
			t.Errorf("%s: %q allowed=%v, want %v (%s)", c.name, c.id, got.Allowed, c.want, got.Reason)
		}
	}

	if got := role(nil, nil).Evaluate(model.ResourceTool, "p1/outil", nil); got.Allowed {
		t.Errorf("the pattern of the models family granted a tool")
	}
}

// Running a WebAssembly module is a right a role names: the wildcard does
// not grant it, and a deny or a template takes it back.
func TestShellCommands_WebAssemblyModules(t *testing.T) {
	lists := func(role, instance model.ListRule) Set {
		return set(model.PolicyDocument{ShellCommands: instance}, model.PolicyDocument{ShellCommands: role})
	}

	// runs tells whether the shell would run a module with these lists: the
	// name is not denied, and an allow list, if any, holds it.
	runs := func(allow, deny []string) bool {
		if slices.Contains(deny, model.WasmCommand) {
			return false
		}

		return allow == nil || slices.Contains(allow, model.WasmCommand)
	}

	cases := []struct {
		name        string
		role        model.ListRule
		instance    model.ListRule
		restriction Restriction
		want        bool
	}{
		{name: "wildcard alone", role: model.ListRule{Allow: []string{model.Wildcard}}},
		{name: "wildcard and the name", role: model.ListRule{Allow: []string{model.Wildcard, model.WasmCommand}}, want: true},
		{name: "a list with the name", role: model.ListRule{Allow: []string{"cat", model.WasmCommand}}, want: true},
		{name: "a list without the name", role: model.ListRule{Allow: []string{"cat", "chmod"}}},
		{name: "denied by the role", role: model.ListRule{Allow: []string{model.Wildcard, model.WasmCommand}, Deny: []string{model.WasmCommand}}},
		{name: "denied by the instance", role: model.ListRule{Allow: []string{model.Wildcard, model.WasmCommand}}, instance: model.ListRule{Deny: []string{model.WasmCommand}}},
		{
			name: "a template that does not list it", role: model.ListRule{Allow: []string{model.Wildcard, model.WasmCommand}},
			restriction: Restriction{model.ResourceShellCommand: {"cat"}},
		},
		{
			name: "a template that lists it", role: model.ListRule{Allow: []string{model.Wildcard, model.WasmCommand}},
			restriction: Restriction{model.ResourceShellCommand: {"cat", model.WasmCommand}}, want: true,
		},
		{
			name: "a template cannot grant it", role: model.ListRule{Allow: []string{model.Wildcard}},
			restriction: Restriction{model.ResourceShellCommand: {"cat", model.WasmCommand}},
		},
	}

	for _, c := range cases {
		allow, deny := lists(c.role, c.instance).ShellCommands(c.restriction)
		if got := runs(allow, deny); got != c.want {
			t.Errorf("%s: runs = %v, want %v (allow %q, deny %q)", c.name, got, c.want, allow, deny)
		}
	}

	if d := lists(model.ListRule{Allow: []string{model.Wildcard}}, model.ListRule{}).Evaluate(model.ResourceShellCommand, model.WasmCommand, nil); d.Allowed {
		t.Errorf("the wildcard grants the reserved command: %+v", d)
	}
}
