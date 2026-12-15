// Command wordcount is an example of a server tool built outside of the
// lightness server, with the SDK alone: text.word_count counts the words,
// characters and lines of a text. Its two tools are also commands of the
// conversation: /wordcount shows the count to the user, /textstats asks the
// agent to comment on it.
package main

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/bornholm/lightness/sdk/plugin"
)

var input = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"text": map[string]any{"type": "string", "description": "The text to count."},
	},
	"required":             []any{"text"},
	"additionalProperties": false,
}

// stats keeps the order of the keys of the JSON it was before: by name.
type stats struct {
	Characters int `json:"characters"`
	Lines      int `json:"lines"`
	Words      int `json:"words"`
}

func count(call plugin.Call) (stats, error) {
	var args struct {
		Text string `json:"text"`
	}
	if err := call.Bind(&args); err != nil {
		return stats{}, err
	}

	lines := 0
	if args.Text != "" {
		lines = strings.Count(strings.TrimSuffix(args.Text, "\n"), "\n") + 1
	}

	return stats{Words: len(strings.Fields(args.Text)), Characters: utf8.RuneCountInString(args.Text), Lines: lines}, nil
}

func main() {
	plugin.Serve(plugin.Tool{
		Name:        "text.stats_for_agent",
		Description: "Counts the words, characters and lines of a text, and asks to comment on them.",
		Input:       input,
		Command: &plugin.Command{
			Name: "textstats", Description: "Demande à l'agent de commenter la longueur d'un texte.", Hint: "<texte>",
			Argument: "text", Prompt: true,
		},
		Handler: func(_ context.Context, call plugin.Call) (plugin.Result, error) {
			counted, err := count(call)
			if err != nil {
				return plugin.Result{}, err
			}

			return plugin.Text(fmt.Sprintf("A text of mine has %d words, %d characters and %d lines. Is it the right length for a short note?", counted.Words, counted.Characters, counted.Lines)), nil
		},
	}, plugin.Tool{
		Name:        "text.word_count",
		Description: "Counts the words, characters and lines of a text.",
		Input:       input,
		Command: &plugin.Command{
			Name: "wordcount", Description: "Compte les mots, les caractères et les lignes d'un texte.", Hint: "<texte>",
			Argument: "text",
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
			counted, err := count(call)
			if err != nil {
				return plugin.Result{}, err
			}

			return plugin.JSON(counted)
		},
	})
}
