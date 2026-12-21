package settings_test

import (
	"encoding/json"
	"strings"
	"testing"

	plugin "github.com/bornholm/lightness/sdk/plugin/settings"
)

func ptr(v int64) *int64 { return new(v) }

func family() plugin.Settings {
	return plugin.Settings{
		Label: "Recherche sur Internet",
		Fields: []plugin.Field{
			{Name: "search", Label: "Recherche permise", Type: plugin.FieldBoolean, Default: true, Combine: plugin.CombineMin},
			{Name: "max_page_bytes", Label: "Taille d'une page", Type: plugin.FieldInteger, Default: 2 << 20, Min: ptr(1024), Max: ptr(64 << 20), Unit: plugin.UnitBytes, Combine: plugin.CombineMin},
			{Name: "floor", Label: "Plancher", Type: plugin.FieldInteger, Default: 5, Combine: plugin.CombineMax},
			{Name: "safe_search", Label: "Filtrage", Type: plugin.FieldChoice, Default: "moderate", Combine: plugin.CombineMax, Choices: []plugin.Choice{
				{Value: "off", Label: "Aucun"}, {Value: "moderate", Label: "Modéré"}, {Value: "strict", Label: "Strict"},
			}},
			{Name: "engine", Label: "Moteur", Type: plugin.FieldString, Default: "searxng"},
			{Name: "blocked", Label: "Mots interdits", Type: plugin.FieldStrings, Default: []string{"défaut"}, Combine: plugin.CombineUnion},
			{Name: "domains", Label: "Domaines", Type: plugin.FieldListRule, Default: plugin.ListRule{}},
		},
	}
}

func TestCheckSettings(t *testing.T) {
	if err := plugin.Check(family()); err != nil {
		t.Fatalf("a valid family was refused: %v", err)
	}

	cases := map[string]func(s *plugin.Settings){
		"no label":            func(s *plugin.Settings) { s.Label = " " },
		"no field":            func(s *plugin.Settings) { s.Fields = nil },
		"bad name":            func(s *plugin.Settings) { s.Fields[0].Name = "Search" },
		"twice":               func(s *plugin.Settings) { s.Fields[1].Name = "search" },
		"unknown type":        func(s *plugin.Settings) { s.Fields[0].Type = "date" },
		"min on a string":     func(s *plugin.Settings) { s.Fields[4].Combine = plugin.CombineMin },
		"union on an integer": func(s *plugin.Settings) { s.Fields[1].Combine = plugin.CombineUnion },
		"bounds on a boolean": func(s *plugin.Settings) { s.Fields[0].Min = ptr(1) },
		"min above max":       func(s *plugin.Settings) { s.Fields[1].Min = ptr(10); s.Fields[1].Max = ptr(1) },
		"default out of bounds": func(s *plugin.Settings) {
			s.Fields[1].Default = 10
		},
		"default of another type": func(s *plugin.Settings) { s.Fields[0].Default = "oui" },
		"no default":              func(s *plugin.Settings) { s.Fields[0].Default = nil },
		"unknown choice default":  func(s *plugin.Settings) { s.Fields[3].Default = "total" },
		"duplicated choice": func(s *plugin.Settings) {
			s.Fields[3].Choices = append(s.Fields[3].Choices, plugin.Choice{Value: "off", Label: "Encore"})
		},
		"choices on a boolean": func(s *plugin.Settings) { s.Fields[0].Choices = []plugin.Choice{{Value: "a", Label: "A"}} },
		"unknown unit":         func(s *plugin.Settings) { s.Fields[1].Unit = "pages" },
	}

	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			s := family()
			s.Fields = append([]plugin.Field{}, s.Fields...)
			change(&s)

			if err := plugin.Check(s); err == nil {
				t.Errorf("the family was accepted")
			}
		})
	}
}

func TestValidateValue(t *testing.T) {
	fields := family().Fields
	byName := map[string]plugin.Field{}
	for _, f := range fields {
		byName[f.Name] = f
	}

	cases := []struct {
		field string
		value string
		ok    bool
	}{
		{"search", `false`, true},
		{"search", `"false"`, false},
		{"max_page_bytes", `4096`, true},
		{"max_page_bytes", `10`, false},
		{"max_page_bytes", `1.5`, false},
		{"max_page_bytes", `"4096"`, false},
		{"safe_search", `"strict"`, true},
		{"safe_search", `"total"`, false},
		{"engine", `"une ligne"`, true},
		{"engine", `"deux\nlignes"`, false},
		{"blocked", `["a","b"]`, true},
		{"blocked", `["a",""]`, false},
		{"domains", `{"allow":["*.gouv.fr"],"deny":["x.gouv.fr"]}`, true},
		{"domains", `{"allow":["a"],"other":[]}`, false},
		{"domains", `{"bound":["a"]}`, false},
		{"search", `true true`, false},
	}

	for _, c := range cases {
		err := plugin.ValidateValue(byName[c.field], json.RawMessage(c.value))
		if (err == nil) != c.ok {
			t.Errorf("%s = %s: ok %v, got %v", c.field, c.value, c.ok, err)
		}
	}
}

func effective(t *testing.T, instance, role map[string]string) map[string]json.RawMessage {
	t.Helper()

	toRaw := func(m map[string]string) map[string]json.RawMessage {
		out := map[string]json.RawMessage{}
		for k, v := range m {
			out[k] = json.RawMessage(v)
		}

		return out
	}

	raw, _, err := plugin.Effective(family(), toRaw(instance), toRaw(role))
	if err != nil {
		t.Fatalf("%+v", err)
	}

	var out map[string]json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("%v", err)
	}

	return out
}

func TestEffective(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		got := effective(t, nil, nil)
		want := map[string]string{
			"search": `true`, "max_page_bytes": `2097152`, "floor": `5`, "safe_search": `"moderate"`,
			"engine": `"searxng"`, "blocked": `["défaut"]`, "domains": `{}`,
		}

		for k, v := range want {
			if string(got[k]) != v {
				t.Errorf("%s = %s, expected %s", k, got[k], v)
			}
		}
	})

	t.Run("override", func(t *testing.T) {
		if got := effective(t, map[string]string{"engine": `"a"`}, nil)["engine"]; string(got) != `"a"` {
			t.Errorf("the instance should stand for the role: %s", got)
		}
		if got := effective(t, map[string]string{"engine": `"a"`}, map[string]string{"engine": `"b"`})["engine"]; string(got) != `"b"` {
			t.Errorf("the role should win: %s", got)
		}
	})

	t.Run("min is a ceiling of the instance", func(t *testing.T) {
		cases := []struct {
			instance, role map[string]string
			want           string
		}{
			{nil, map[string]string{"max_page_bytes": `4096`}, `4096`},
			{map[string]string{"max_page_bytes": `8192`}, map[string]string{"max_page_bytes": `65536`}, `8192`},
			{map[string]string{"max_page_bytes": `8192`}, map[string]string{"max_page_bytes": `4096`}, `4096`},
			// The default above the ceiling is brought down to it.
			{map[string]string{"max_page_bytes": `8192`}, nil, `8192`},
		}

		for _, c := range cases {
			if got := effective(t, c.instance, c.role)["max_page_bytes"]; string(got) != c.want {
				t.Errorf("%v %v: %s, expected %s", c.instance, c.role, got, c.want)
			}
		}

		if got := effective(t, map[string]string{"search": `false`}, map[string]string{"search": `true`})["search"]; string(got) != `false` {
			t.Errorf("a role may not turn on what the instance turned off: %s", got)
		}
	})

	t.Run("max is a floor of the instance", func(t *testing.T) {
		if got := effective(t, map[string]string{"floor": `10`}, map[string]string{"floor": `3`})["floor"]; string(got) != `10` {
			t.Errorf("the floor of the instance should hold: %s", got)
		}
		if got := effective(t, map[string]string{"safe_search": `"strict"`}, map[string]string{"safe_search": `"off"`})["safe_search"]; string(got) != `"strict"` {
			t.Errorf("the strictest choice should hold: %s", got)
		}
	})

	t.Run("union", func(t *testing.T) {
		got := effective(t, map[string]string{"blocked": `["a","b"]`}, map[string]string{"blocked": `["b","c"]`})["blocked"]
		if string(got) != `["a","b","c"]` {
			t.Errorf("the lists should add up: %s", got)
		}
	})

	t.Run("list rule", func(t *testing.T) {
		raw := effective(t,
			map[string]string{"domains": `{"allow":["*.gouv.fr","*.fr"],"deny":["x.gouv.fr"]}`},
			map[string]string{"domains": `{"allow":["*.gouv.fr","*.com"],"deny":["y.gouv.fr"]}`},
		)["domains"]

		var rule plugin.ListRule
		if err := json.Unmarshal(raw, &rule); err != nil {
			t.Fatal(err)
		}

		for host, want := range map[string]bool{
			"www.service-public.gouv.fr":  true,
			"X.gouv.fr":                   false, // denied by the instance
			"y.gouv.fr":                   false, // denied by the role
			"exemple.com":                 false, // allowed by the role, not by the instance
			"exemple.fr":                  false, // allowed by the instance, not by the role
			"x.gouv.fr.":                  false, // a trailing dot changes nothing
			"www.service-public.gouv.fr.": true,
		} {
			if got := rule.Allows(host); got != want {
				t.Errorf("%s: %v, expected %v (%s)", host, got, want, raw)
			}
		}

		// A role that allows nothing of its own keeps the instance's allow.
		raw = effective(t, map[string]string{"domains": `{"allow":["*.fr"]}`}, map[string]string{"domains": `{"deny":["a.fr"]}`})["domains"]
		rule = plugin.ListRule{}
		_ = json.Unmarshal(raw, &rule)
		if !rule.Allows("b.fr") || rule.Allows("a.fr") || rule.Allows("b.com") {
			t.Errorf("unexpected rule %s", raw)
		}
	})

	t.Run("a stale value is ignored and named", func(t *testing.T) {
		_, ignored, err := plugin.Effective(family(),
			map[string]json.RawMessage{"max_page_bytes": json.RawMessage(`1`), "renamed": json.RawMessage(`4096`)},
			map[string]json.RawMessage{"safe_search": json.RawMessage(`"total"`), "gone": json.RawMessage(`1`)},
		)
		if err != nil {
			t.Fatal(err)
		}

		// A key of no field is named too: it may be a ceiling renamed.
		if strings.Join(ignored, ",") != "instance.max_page_bytes,role.safe_search,instance.renamed,role.gone" {
			t.Errorf("ignored: %v", ignored)
		}
	})
}

func TestMatch(t *testing.T) {
	cases := []struct {
		pattern, value string
		want           bool
	}{
		{"*", "anything", true},
		{"*.gouv.fr", "a.b.gouv.fr", true},
		{"*.gouv.fr", "gouv.fr", false},
		{"gouv.fr", "GOUV.FR", true},
		{"a*b*c", "axxbyyc", true},
		{"a*b*c", "axxbyy", false},
		{"", "", true},
		{"", "a", false},
	}

	for _, c := range cases {
		if got := plugin.Match(c.pattern, c.value); got != c.want {
			t.Errorf("Match(%q, %q) = %v, expected %v", c.pattern, c.value, got, c.want)
		}
	}
}
