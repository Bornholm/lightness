package view

import (
	"context"
	"strings"
	"testing"
)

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

// TestMainNavItem checks the whole tag: templ writes what it does not read as
// code between two attributes, an "else" for instance, in the page.
func TestMainNavItem(t *testing.T) {
	for _, test := range []struct {
		page, section bool
		want          string
	}{
		{false, false, `<a href="/x">`},
		{true, false, `<a href="/x" aria-current="page">`},
		{false, true, `<a href="/x" aria-current="true">`},
		{true, true, `<a href="/x" aria-current="page">`},
	} {
		var out strings.Builder
		if err := mainNavItem("X", "/x", "home", test.page, test.section).Render(context.Background(), &out); err != nil {
			t.Fatal(err)
		}

		if !strings.HasPrefix(out.String(), test.want) {
			t.Errorf("page %v, section %v: %s", test.page, test.section, out.String())
		}
	}
}
