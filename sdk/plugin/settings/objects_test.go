package settings

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func collection() ObjectType {
	return ObjectType{
		ID: "collection", Label: "Collection", Plural: "Collections", Scopes: []ObjectScope{ScopeInstance, ScopePersonal},
		Fields: []ObjectField{
			{Name: "description", Label: "Description", Type: FieldString, Required: true},
			{Name: "every", Label: "Intervalle", Type: FieldInteger, Min: ptr(5)},
			{Name: "rules", Label: "Règles", Type: FieldGroup, Required: true, Fields: []ObjectField{
				{Name: "location", Label: "Emplacement", Type: FieldLocation, Required: true},
				{Name: "include", Label: "Inclure", Type: FieldPatterns, Default: []string{"**"}},
				{Name: "exclude", Label: "Exclure", Type: FieldPatterns},
			}},
		},
	}
}

func ptr(v int64) *int64 { return &v }

func TestCheckObjectTypes(t *testing.T) {
	if err := CheckObjectTypes([]ObjectType{collection()}); err != nil {
		t.Fatal(err)
	}

	for name, change := range map[string]func(*ObjectType){
		"ID":               func(o *ObjectType) { o.ID = "Collection" },
		"plural":           func(o *ObjectType) { o.Plural = " " },
		"no scope":         func(o *ObjectType) { o.Scopes = nil },
		"unknown scope":    func(o *ObjectType) { o.Scopes = []ObjectScope{"role"} },
		"no field":         func(o *ObjectType) { o.Fields = nil },
		"twice":            func(o *ObjectType) { o.Fields = append(o.Fields, o.Fields[0]) },
		"list rule":        func(o *ObjectType) { o.Fields[0].Type = FieldListRule },
		"group in a group": func(o *ObjectType) { o.Fields[2].Fields = collection().Fields },
		"bad default":      func(o *ObjectType) { o.Fields[2].Fields[1].Default = []string{"../x"} },
		"location default": func(o *ObjectType) { o.Fields[2].Fields[0].Default = "l1" },
		"agent field":      func(o *ObjectType) { o.AgentField = "nothing" },
		"required number":  func(o *ObjectType) { o.Fields[1].Required = true },
		"choice, no value": func(o *ObjectType) { o.Fields[0].Type = FieldChoice },
	} {
		o := collection()
		change(&o)
		if CheckObjectTypes([]ObjectType{o}) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if CheckObjectTypes([]ObjectType{collection(), collection()}) == nil {
		t.Error("the same type twice: accepted")
	}
}

func TestNormalizeObject(t *testing.T) {
	got, locations, err := NormalizeObject(collection(), json.RawMessage(`{"description":"Devis","rules":[{"location":"l2"},{"location":"l1","include":["Projets/*/devis/**"]},{"location":"l2","exclude":null}]}`))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"description":"Devis","every":5,"rules":[{"exclude":[],"include":["**"],"location":"l2"},{"exclude":[],"include":["Projets/*/devis/**"],"location":"l1"},{"exclude":[],"include":["**"],"location":"l2"}]}`
	if string(got) != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if !slices.Equal(locations, []string{"l2", "l1"}) {
		t.Errorf("locations = %v", locations)
	}

	// Normalizing twice changes nothing.
	if again, _, err := NormalizeObject(collection(), got); err != nil || string(again) != want {
		t.Errorf("again: %s, %v", again, err)
	}

	for values, path := range map[string]string{
		`{}`:                                  "description",
		`{"description":"a"}`:                 "rules",
		`{"description":"a","rules":[]}`:      "rules",
		`{"description":"a","rules":[{}]}`:    "rules.0.location",
		`{"description":"a","rules":["x"]}`:   "rules.0",
		`{"description":"a","rules":{"a":1}}`: "rules",
		`{"description":"a","every":4,"rules":[{"location":"l"}]}`:                              "every",
		`{"description":"a","rules":[{"location":"l"},{"location":"l","include":["/etc/**"]}]}`: "rules.1.include",
		`{"description":"a","rules":[{"location":"l","owner":"alice"}]}`:                        "rules.0.owner",
		`{"description":"a","rules":[{"location":"l"}],"admin":true}`:                           "admin",
	} {
		_, _, err := NormalizeObject(collection(), json.RawMessage(values))
		var field *FieldError
		if !errors.As(err, &field) || field.Path != path {
			t.Errorf("%s: %v, want a fault at %s", values, err, path)
		}
	}
}

func TestMatchPath(t *testing.T) {
	for _, c := range []struct {
		pattern, path string
		want          bool
	}{
		{"**", "a.md", true},
		{"**", "x/y/a.md", true},
		{"*", "x/a.md", false},
		{"*.md", "A.MD", true},
		{"**/*.md", "a.md", true},
		{"**/*.md", "x/y/a.md", true},
		{"**/*.md", "x/a.txt", false},
		{"Projets/**", "projets/a/b.odt", true},
		{"Projets/**", "Projets2/a.odt", false},
		{"Projets/*/devis/**", "Projets/Acme/devis/2026/été.odt", true},
		{"Projets/*/devis/**", "Projets/Acme/x/devis/a.odt", false},
		{"**/brouillons/**", "a/b/Brouillons/c.md", true},
		{"**/brouillons/**", "brouillons/c.md", true},
		{"note?.md", "noté.md", false},
		{"not?.md", "noté.md", true},
		{"É*", "été.md", true},
		{"a/**/b/**/c", "a/x/b/y/z/b/c", true},
		{"[a].md", "a.md", false},
	} {
		if got := MatchPath(c.pattern, c.path); got != c.want {
			t.Errorf("MatchPath(%q, %q) = %v", c.pattern, c.path, got)
		}
	}

	// Many "**" stay cheap on a deep path that does not match.
	started := time.Now()
	if MatchPath(strings.Repeat("**/a/", 100)+"b", strings.Repeat("a/", 500)+"c") {
		t.Error("matched")
	}
	if took := time.Since(started); took > time.Second {
		t.Errorf("took %s", took)
	}

	for _, pattern := range []string{"", "/a", "a//b", "../a", "a/./b", "a**", `a\b`, "a\nb", "dossier/"} {
		if CheckPathPattern(pattern) == nil {
			t.Errorf("%q: accepted", pattern)
		}
	}
}

func TestMatchUnder(t *testing.T) {
	for _, c := range []struct {
		pattern, dir string
		want         bool
	}{
		{"AO/**", "ao", true},
		{"AO/**", "AO/2026/x", true},
		{"AO/**", "Projets", false},
		{"AO/**", "Projets/AO", false},
		{"**", "x/y", true},
		{"**/*.md", "x/y", true},
		{"*.md", "x", false},
		{"AO", "AO", false},
		{"Projets/*/devis/**", "Projets", true},
		{"Projets/*/devis/**", "Projets/a", true},
		{"Projets/*/devis/**", "Projets/a/devis", true},
		{"Projets/*/devis/**", "Projets/a/plans", false},
	} {
		if got := MatchUnder(c.pattern, c.dir); got != c.want {
			t.Errorf("MatchUnder(%q, %q) = %v", c.pattern, c.dir, got)
		}
	}
}
