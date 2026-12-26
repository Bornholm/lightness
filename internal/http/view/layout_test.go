package view

import "testing"

func TestInitials(t *testing.T) {
	for name, want := range map[string]string{
		"Ada Lovelace":             "AL",
		"ada.lovelace@example.org": "AL",
		"élodie":                   "É",
		"Jean-Paul Dupont":         "JP",
		"  ":                       "?",
		"":                         "?",
	} {
		if got := initials(name); got != want {
			t.Errorf("initials(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestShortLabel(t *testing.T) {
	for label, want := range map[string]string{
		"Collections":              "Collections",
		"Collections de documents": "Collections",
		"Mes objets":               "Mes objets",
	} {
		if got := shortLabel(label); got != want {
			t.Errorf("shortLabel(%q) = %q, want %q", label, got, want)
		}
	}
}
