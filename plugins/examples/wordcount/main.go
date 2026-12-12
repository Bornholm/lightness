// Command wordcount is an example of a server tool built outside of the
// lightness server, with the SDK alone: text.word_count counts the words,
// characters and lines of a text.
package main

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/bornholm/lightness/sdk/plugin"
)

func main() {
	plugin.Serve(plugin.Tool{
		Name:        "text.word_count",
		Description: "Counts the words, characters and lines of a text.",
		Input: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"text": map[string]any{"type": "string", "description": "The text to count."},
			},
			"required":             []any{"text"},
			"additionalProperties": false,
		},
		Output: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"words":      map[string]any{"type": "integer"},
				"characters": map[string]any{"type": "integer"},
				"lines":      map[string]any{"type": "integer"},
			},
			"required": []any{"words", "characters", "lines"},
		},
		Handler: func(_ context.Context, call plugin.Call) (plugin.Result, error) {
			var args struct {
				Text string `json:"text"`
			}
			if err := call.Bind(&args); err != nil {
				return plugin.Result{}, err
			}

			lines := 0
			if args.Text != "" {
				lines = strings.Count(strings.TrimSuffix(args.Text, "\n"), "\n") + 1
			}

			return plugin.JSON(map[string]int{
				"words":      len(strings.Fields(args.Text)),
				"characters": utf8.RuneCountInString(args.Text),
				"lines":      lines,
			})
		},
	})
}
