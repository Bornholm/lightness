package main

import (
	"slices"
	"strconv"
	"testing"

	"github.com/bornholm/lightness/sdk/plugin"
)

func TestPatternsOf(t *testing.T) {
	rules := []rule{
		{Location: "a", Include: []string{"AO/**", "Devis/**"}},
		{Location: "a", Include: []string{"AO/**"}, Exclude: []string{"AO/x/**"}},
		{Location: "b", Include: []string{"AO/**", "**"}},
	}
	if got := patternsOf("a", rules); !slices.Equal(got, []string{"AO/**", "Devis/**"}) {
		t.Errorf("a: %v", got)
	}
	if got := patternsOf("b", rules); got != nil {
		t.Errorf("b: %v", got)
	}

	// Too many for the server: every file is asked for.
	var many []string
	for i := range 101 {
		many = append(many, strconv.Itoa(i)+"/**")
	}
	if got := patternsOf("c", []rule{{Location: "c", Include: many}}); got != nil {
		t.Errorf("c: %d patterns", len(got))
	}
}

// The preview and the job both ask the server for the folders of the rules.
func TestListingsNameTheirPatterns(t *testing.T) {
	e := newEnv(t)
	e.server.files["l1"] = map[string]string{"AO/a.md": "Le toit.", "b.md": "Le chat."}
	c := object("c", rule{Location: "l1", Include: []string{"AO/**"}})

	e.sync(c)
	if !slices.Equal(e.server.listed, []string{"AO/**"}) {
		t.Errorf("job: %q", e.server.listed)
	}

	e.server.listed = nil
	if _, err := preview(t.Context(), e.server, []plugin.Object{c}, nil, converter{}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(e.server.listed, []string{"AO/**"}) {
		t.Errorf("preview: %q", e.server.listed)
	}
}
