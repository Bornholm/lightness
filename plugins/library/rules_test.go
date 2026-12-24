package main

import (
	"slices"
	"strconv"
	"testing"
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
