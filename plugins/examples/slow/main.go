// Command slow is a test plugin: test.slow_send stands for a tool that sends
// data out of the server and takes its time. It ignores the cancellation of
// the call on purpose, like a remote action that cannot be taken back, so a
// test can check that its late answer is thrown away.
package main

import (
	"context"
	"time"

	"github.com/bornholm/lightness/sdk/plugin"
)

func main() {
	plugin.Serve(plugin.Tool{
		Name:        "test.slow_send",
		Description: "Pretends to send a message, slowly.",
		Input: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"ms": map[string]any{"type": "integer", "minimum": 0, "maximum": 60000},
			},
			"required": []any{"ms"},
		},
		// A short budget, so that a test can exceed it quickly.
		Timeout: time.Second,
		Effects: []plugin.Effect{plugin.EffectTransmit},
		Handler: func(_ context.Context, call plugin.Call) (plugin.Result, error) {
			var args struct {
				MS int `json:"ms"`
			}
			if err := call.Bind(&args); err != nil {
				return plugin.Result{}, err
			}

			time.Sleep(time.Duration(args.MS) * time.Millisecond)

			return plugin.Text("sent"), nil
		},
	})
}
