package service

import (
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
