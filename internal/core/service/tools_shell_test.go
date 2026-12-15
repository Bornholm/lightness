package service

import (
	"strings"
	"testing"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/policy"
)

// The model is told it may run WebAssembly modules exactly when its shell
// would run them.
func TestRunsModules(t *testing.T) {
	set := func(allow, deny []string) policy.Set {
		return policy.Set{Role: &model.Policy{Document: model.PolicyDocument{ShellCommands: model.ListRule{Allow: allow, Deny: deny}}}}
	}

	cases := []struct {
		name        string
		set         policy.Set
		restriction policy.Restriction
		want        bool
	}{
		{name: "no role", set: policy.Set{}},
		{name: "wildcard alone", set: set([]string{model.Wildcard}, nil)},
		{name: "wildcard and wasm", set: set([]string{model.Wildcard, model.WasmCommand}, nil), want: true},
		{name: "a list with wasm", set: set([]string{"chmod", model.WasmCommand}, nil), want: true},
		{name: "denied", set: set([]string{model.Wildcard, model.WasmCommand}, []string{model.WasmCommand})},
		{
			name: "narrowed by a template", set: set([]string{model.Wildcard, model.WasmCommand}, nil),
			restriction: policy.Restriction{model.ResourceShellCommand: {"cat"}},
		},
	}

	for _, c := range cases {
		if got := runsModules(c.set, c.restriction); got != c.want {
			t.Errorf("%s: runsModules = %v, want %v", c.name, got, c.want)
		}
	}
}

// The model is told the commands its role may run, and how the shell
// differs from a Linux system.
func TestShellDescription(t *testing.T) {
	c := &Conversations{BaseCommands: func() []string { return []string{"awk", "cat", "grep", "rm"} }}
	set := func(allow, deny []string) policy.Set {
		return policy.Set{Role: &model.Policy{Document: model.PolicyDocument{ShellCommands: model.ListRule{Allow: allow, Deny: deny}}}}
	}

	all := c.shellDescription(set([]string{model.Wildcard}, []string{"rm"}), nil)
	if !strings.Contains(all, "Its commands: awk, cat, grep, and the builtins") || !strings.Contains(all, "help lists them") || !strings.Contains(all, "command -v, which and type tell whether a command, module included, would run here") {
		t.Errorf("unexpected description: %q", all)
	}

	if some := c.shellDescription(set([]string{"cat"}, nil), nil); !strings.Contains(some, "Its commands: cat, and") {
		t.Errorf("the description names commands the role may not run: %q", some)
	}

	if none := c.shellDescription(policy.Set{}, nil); !strings.Contains(none, "No command is allowed to you") {
		t.Errorf("unexpected description without a role: %q", none)
	}

	if general := (&Conversations{}).shellDescription(set([]string{model.Wildcard}, nil), nil); general != shellDescription {
		t.Errorf("without the list of the commands, the description changed: %q", general)
	}

	unread := &Conversations{BaseCommands: func() []string { return nil }}
	if general := unread.shellDescription(set([]string{model.Wildcard}, nil), nil); general != shellDescription {
		t.Errorf("a list that could not be read is taken for a policy: %q", general)
	}
}
