package http

import (
	"testing"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
)

func TestModelNames(t *testing.T) {
	day := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	n := newModelNames([]model.LLMProvider{
		{ID: "u2", Name: "Xolo", CreatedAt: day.Add(time.Hour), DiscoverModels: true},
		{ID: "u1", Name: "Xolo", CreatedAt: day, DiscoverModels: true},
		{ID: "u3", Name: "Modèles de l'été", CreatedAt: day},
		{ID: "u4", Name: "日本", CreatedAt: day},
	}, []model.LLMModel{
		{ID: "m1", ProviderID: "u3", Name: "large"},
		{ID: "m2", ProviderID: "u3", Name: "double"},
		{ID: "m3", ProviderID: "u3", Name: "double"},
		{ID: "m4", ProviderID: "u3", Name: "avec espace"},
		{ID: "m5", ProviderID: "u1", Name: "large"},
		{ID: "m6", ProviderID: "u4", Name: "large"},
	})

	for id, want := range map[string]string{
		"u1/cadoles/anon": "xolo/cadoles/anon",
		"u2/cadoles/anon": "xolo-2/cadoles/anon",
		"u1/*":            "xolo/*",
		"m1":              "modeles-de-l-ete/large",
		"m6":              "fournisseur/large",
		// No name of their own: two alike, a space, a name the provider may list.
		"u1/a,b": "u1/a,b",
		"m2":     "m2", "m3": "m3", "m4": "m4", "m5": "m5",
		// Not a discovering provider, a provider that is gone, the wildcard.
		"u3/x": "u3/x", "gone/x": "gone/x", "*": "*",
	} {
		if got := n.name(id); got != want {
			t.Errorf("name(%q) = %q, want %q", id, got, want)
		}
		if got := n.id(want); got != id {
			t.Errorf("id(%q) = %q, want %q", want, got, id)
		}
		// The identifier itself is still accepted.
		if got := n.id(id); got != id {
			t.Errorf("id(%q) = %q", id, got)
		}
	}
}
