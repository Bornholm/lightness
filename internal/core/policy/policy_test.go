package policy

import (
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
