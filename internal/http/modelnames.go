package http

import (
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/pkg/errors"
)

// modelNames gives the models a name an administrator can read and type:
// "xolo/large" rather than the identifier of the provider. The name exists in
// the forms only. The policies and the objects keep the identifiers, so
// renaming a provider changes no rule.
type modelNames struct {
	slugs map[string]string
	// ids and names hold the declared models, both ways.
	ids, names map[string]string
	// discovering holds the providers that list their models, by slug.
	discovering map[string]string
}

func (s *Server) modelNames(r *http.Request) (*modelNames, error) {
	providers, err := s.LLMStore.ListProviders(r.Context())
	if err != nil {
		return nil, errors.WithStack(err)
	}

	models, err := s.LLMStore.ListModels(r.Context())
	if err != nil {
		return nil, errors.WithStack(err)
	}

	return newModelNames(providers, models), nil
}

func newModelNames(providers []model.LLMProvider, models []model.LLMModel) *modelNames {
	n := &modelNames{slugs: map[string]string{}, ids: map[string]string{}, names: map[string]string{}, discovering: map[string]string{}}

	// Of two providers with the same name, the older keeps the plain slug.
	providers = slices.Clone(providers)
	slices.SortFunc(providers, func(a, b model.LLMProvider) int {
		if order := a.CreatedAt.Compare(b.CreatedAt); order != 0 {
			return order
		}

		return strings.Compare(a.ID, b.ID)
	})

	taken := map[string]bool{}
	for _, p := range providers {
		base := model.Slug(p.Name)
		if base == "" {
			base = "fournisseur"
		}

		slug := base
		for i := 2; taken[slug]; i++ {
			slug = base + "-" + strconv.Itoa(i)
		}

		taken[slug] = true
		n.slugs[p.ID] = slug
		if p.DiscoverModels {
			n.discovering[slug] = p.ID
		}
	}

	twice := map[string]bool{}
	for _, m := range models {
		slug, known := n.slugs[m.ProviderID]
		// The provider may list a model of the same name, and the field of the
		// forms cuts at spaces and commas: such a model keeps its identifier.
		if !known || n.discovering[slug] != "" || !oneWord(m.Name) {
			continue
		}

		name := slug + model.DiscoveredSeparator + m.Name
		if twice[name] || n.ids[name] != "" {
			twice[name] = true
			delete(n.names, n.ids[name])
			delete(n.ids, name)

			continue
		}
		n.ids[name], n.names[m.ID] = m.ID, name
	}

	return n
}

// oneWord tells whether the field of the forms keeps a name whole.
func oneWord(name string) bool {
	words := splitWords(name)

	return len(words) == 1 && words[0] == name
}

// name returns the name of a model, or its identifier when it has none.
func (n *modelNames) name(id string) string {
	if name, ok := n.names[id]; ok {
		return name
	}

	provider, rest, ok := strings.Cut(id, model.DiscoveredSeparator)
	if slug := n.slugs[provider]; ok && slug != "" && n.discovering[slug] == provider && oneWord(rest) {
		return slug + model.DiscoveredSeparator + rest
	}

	return id
}

// id returns the identifier a name stands for. What is not a name is returned
// as it is: an identifier, or something typed by mistake.
func (n *modelNames) id(name string) string {
	if id, ok := n.ids[name]; ok {
		return id
	}

	slug, rest, ok := strings.Cut(name, model.DiscoveredSeparator)
	if provider := n.discovering[slug]; ok && provider != "" {
		return model.DiscoveredID(provider, rest)
	}

	return name
}

func (n *modelNames) resolve(names []string) []string {
	ids := make([]string, 0, len(names))
	for _, name := range names {
		ids = append(ids, n.id(name))
	}

	return ids
}
