// Command library is a server plugin of lightness: people search and read
// collections of documents, which an administrator makes from the files of
// read-only locations.
//
// It opens no connection. The server hands it the files during its background
// job, and the collections of the caller with each call of a tool.
package main

import (
	"log/slog"
	"os"
	"runtime/debug"
	"time"

	"github.com/bornholm/lightness/sdk/plugin"
)

// The engine computes one section at a time, and the collector keeps the
// memory of the process near this target.
const memoryTarget = 250 << 20

func main() {
	debug.SetMemoryLimit(memoryTarget)
	debug.SetGCPercent(40)
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))

	plugin.ServePlugin(newLibrary(plugin.DataDir()).plugin())
}

const collectionType = "collection"

func (l *library) plugin() plugin.Plugin {
	return plugin.Plugin{
		Settings: &plugin.Settings{
			Label: "Collections de documents personnelles",
			Fields: []plugin.Field{
				{Name: "personal_files", Label: "Documents par utilisateur", Type: plugin.FieldInteger, Default: 2000, Min: new(int64(0)), Max: new(int64(1_000_000)), Combine: plugin.CombineMin,
					Help: "Pour l'ensemble des collections personnelles d'un utilisateur. Au-delà, les documents ne sont pas indexés."},
				{Name: "personal_bytes", Label: "Taille par utilisateur", Type: plugin.FieldInteger, Unit: plugin.UnitBytes, Default: 500 << 20, Min: new(int64(0)), Combine: plugin.CombineMin,
					Help: "Taille totale des fichiers d'un utilisateur à indexer."},
			},
		},
		Objects: []plugin.ObjectType{{
			ID: collectionType, Label: "Collection de documents", Plural: "Collections de documents",
			Description:  "Des documents dans lesquels l'agent cherche, pris dans les emplacements en lecture.",
			Scopes:       []plugin.ObjectScope{plugin.ScopeInstance, plugin.ScopePersonal},
			ShareWarning: "Le rôle pourra lire tous les documents de la collection, même ceux dont l'accès est restreint à leur emplacement d'origine.",
			AgentField:   "description",
			Fields: []plugin.ObjectField{
				{Name: "description", Label: "Description", Type: plugin.FieldString, Required: true,
					Help: "L'agent la lit pour savoir quand chercher ici, par exemple « Devis envoyés aux clients depuis 2022 »."},
				{Name: "rules", Label: "Règles", Type: plugin.FieldGroup, Required: true,
					Help: "Un fichier entre dans la collection dès qu'une règle le retient.",
					Fields: []plugin.ObjectField{
						{Name: "location", Label: "Emplacement", Type: plugin.FieldLocation, Required: true},
						{Name: "include", Label: "Fichiers à inclure", Type: plugin.FieldPatterns, Required: true, Default: []string{"**"},
							Help: "Un motif par ligne, par exemple Projets/*/devis/** ou **/*.pdf."},
						{Name: "exclude", Label: "Fichiers à exclure", Type: plugin.FieldPatterns,
							Help: "Un motif par ligne, par exemple **/brouillons/**."},
					}},
			},
		}},
		Tools: []plugin.Tool{
			{
				Name: "library.search",
				Description: "Searches the collections of documents and returns the best matching documents with excerpts. " +
					"Ask with the words of the subject, in the language of the documents. Cite the path of the documents you use. " +
					"The fewer documents you ask for, the longer their excerpts. " +
					"Read a document in full with library_read when an excerpt is not enough.",
				Input: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"query":      map[string]any{"type": "string", "minLength": 1, "maxLength": 1000, "description": "What to look for."},
						"collection": map[string]any{"type": "string", "maxLength": 200, "description": "The name of one collection. All of them when left out."},
						"limit":      map[string]any{"type": "integer", "minimum": 1, "maximum": maxResults, "description": "How many documents to return, 6 when left out. Ask for more only to list documents."},
					},
					"required": []any{"query"}, "additionalProperties": false,
				},
				ObjectType: collectionType, Effects: []plugin.Effect{plugin.EffectRead}, Timeout: time.Minute, Handler: l.search,
			},
			{
				Name:        "library.read",
				Description: "Reads a document of the collections, by the identifier library_search gives. A long document comes in parts: ask again with the offset the answer gives.",
				Input: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"document": map[string]any{"type": "string", "minLength": 1, "maxLength": 64, "description": "The identifier of the document."},
						"offset":   map[string]any{"type": "integer", "minimum": 0, "description": "Where to start, 0 when left out."},
					},
					"required": []any{"document"}, "additionalProperties": false,
				},
				ObjectType: collectionType, Effects: []plugin.Effect{plugin.EffectRead}, Timeout: time.Minute, Handler: l.read,
			},
		},
		Job: &plugin.Job{Label: "Indexer les collections de documents", Interval: time.Hour, Run: l.run, Preview: l.preview},
	}
}
