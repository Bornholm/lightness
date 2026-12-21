package view

import (
	"testing"

	"github.com/bornholm/lightness/sdk/plugin/settings"
)

// A decimal is read in a larger unit, and refused in the base one.
func TestParseSettingInteger(t *testing.T) {
	count := settings.Field{Name: "max_results", Label: "Résultats", Type: settings.FieldInteger, Default: 10}
	size := settings.Field{Name: "max_bytes", Label: "Taille", Type: settings.FieldInteger, Default: 1 << 20, Unit: settings.UnitBytes}

	cases := []struct {
		field settings.Field
		value string
		want  string
	}{
		{count, "3", "3"},
		{count, "1.5", ""},
		{count, "1,5", ""},
		{size, "0,5", "524288"},
	}

	for _, c := range cases {
		raw, err := ParseSetting(c.field, c.value, "", "")
		if got := string(raw); (c.want == "") != (err != nil) || got != c.want {
			t.Errorf("%s = %q: got %s, %v", c.field.Name, c.value, got, err)
		}
	}
}
