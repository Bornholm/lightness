// Command counter is a test plugin: test.count answers how many calls reached
// it since it started. A test that expects a call to be refused before the
// plugin checks that the count did not move.
package main

import (
	"context"
	"sync/atomic"

	"github.com/bornholm/lightness/sdk/plugin"
)

var calls atomic.Int64

func main() {
	plugin.Serve(plugin.Tool{
		Name:        "test.count",
		Description: "Counts the calls that reached the plugin.",
		Input: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"label": map[string]any{"type": "string", "maxLength": 32},
			},
			"additionalProperties": false,
		},
		Output: map[string]any{
			"type":       "object",
			"properties": map[string]any{"count": map[string]any{"type": "integer"}},
			"required":   []any{"count"},
		},
		Handler: func(context.Context, plugin.Call) (plugin.Result, error) {
			return plugin.JSON(map[string]any{"count": calls.Add(1)})
		},
	})
}
