// Command web-search is the server plugin that lets the agent search the
// Internet and read the pages it finds: web.search asks a SearXNG instance of
// the operator, web.fetch reads a page and returns its main content as
// Markdown.
//
// It needs network access, given by its descriptor, and applies the rules
// the administrator sets in the policies itself: which domains a page may
// come from, how large it may be, how many searches and reads a turn may
// make. Its connections go through the dialer of the SDK: public addresses
// only, and the SearXNG instance the operator admits.
package main

import (
	"github.com/bornholm/lightness/sdk/plugin"
)

func main() {
	p := newPlugin()

	plugin.ServePlugin(plugin.Plugin{
		Settings: family(),
		Tools:    []plugin.Tool{p.searchTool(), p.fetchTool()},
	})
}

func bound(v int64) *int64 { return new(v) }

// Settings are the effective settings of a call, as family declares them.
type Settings struct {
	Search             bool            `json:"search"`
	Fetch              bool            `json:"fetch"`
	Domains            plugin.ListRule `json:"domains"`
	MaxPageBytes       int64           `json:"max_page_bytes"`
	MaxResultChars     int             `json:"max_result_chars"`
	MaxResults         int             `json:"max_results"`
	MaxSearchesPerTurn int             `json:"max_searches_per_turn"`
	MaxFetchesPerTurn  int             `json:"max_fetches_per_turn"`
	TimeoutMs          int             `json:"timeout_ms"`
	SafeSearch         string          `json:"safe_search"`
}

// Deployment is what the operator writes in the descriptor.
type Deployment struct {
	// SearXNGURL is the base address of the SearXNG instance, with the JSON
	// format enabled. Its host must be in network.allowed_hosts when it is
	// internal.
	SearXNGURL string `json:"searxng_url"`
	// Language is the language of the searches when the agent gives none,
	// "fr" for instance. Empty lets SearXNG choose.
	Language string `json:"language"`
}

func family() *plugin.Settings {
	return &plugin.Settings{
		Label:       "Recherche sur Internet",
		Description: "Ce que l'agent peut chercher et lire sur Internet avec les outils web.search et web.fetch.",
		Fields: []plugin.Field{
			{
				Name: "search", Label: "Recherche permise", Type: plugin.FieldBoolean, Default: true, Combine: plugin.CombineMin,
				Help: "L'agent peut lancer des recherches.",
			},
			{
				Name: "fetch", Label: "Lecture de pages permise", Type: plugin.FieldBoolean, Default: true, Combine: plugin.CombineMin,
				Help: "L'agent peut lire le contenu d'une page à partir de son adresse.",
			},
			{
				Name: "domains", Label: "Domaines", Type: plugin.FieldListRule, Default: plugin.ListRule{},
				Help: "Les domaines des pages que l'agent peut lire, et des résultats qu'il voit. « *.gouv.fr » couvre les sous-domaines. Vide : tous.",
			},
			{
				Name: "max_page_bytes", Label: "Taille d'une page", Type: plugin.FieldInteger, Default: 2 << 20,
				Min: bound(16 << 10), Max: bound(32 << 20), Unit: plugin.UnitBytes, Combine: plugin.CombineMin,
				Help: "Au-delà, la page est lue jusqu'à cette taille.",
			},
			{
				Name: "max_result_chars", Label: "Caractères rendus par lecture", Type: plugin.FieldInteger, Default: 20000,
				Min: bound(1000), Max: bound(200000), Combine: plugin.CombineMin,
				Help: "Le texte d'une page au-delà se lit en plusieurs fois.",
			},
			{
				Name: "max_results", Label: "Résultats par recherche", Type: plugin.FieldInteger, Default: 10,
				Min: bound(1), Max: bound(20), Combine: plugin.CombineMin,
			},
			{
				Name: "max_searches_per_turn", Label: "Recherches par tour", Type: plugin.FieldInteger, Default: 10,
				Min: bound(1), Max: bound(100), Combine: plugin.CombineMin,
			},
			{
				Name: "max_fetches_per_turn", Label: "Lectures par tour", Type: plugin.FieldInteger, Default: 20,
				Min: bound(1), Max: bound(200), Combine: plugin.CombineMin,
			},
			{
				Name: "timeout_ms", Label: "Délai d'une requête", Type: plugin.FieldInteger, Default: 15000,
				Min: bound(1000), Max: bound(60000), Unit: plugin.UnitMilliseconds, Combine: plugin.CombineMin,
			},
			{
				Name: "safe_search", Label: "Filtrage des contenus", Type: plugin.FieldChoice, Default: "moderate", Combine: plugin.CombineMax,
				Help: "Le filtrage des contenus pour adultes que demande la recherche.",
				Choices: []plugin.Choice{
					{Value: "off", Label: "Aucun"}, {Value: "moderate", Label: "Modéré"}, {Value: "strict", Label: "Strict"},
				},
			},
		},
	}
}
