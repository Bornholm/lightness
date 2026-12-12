// Command crash is a test plugin: test.crash kills its own process in the
// middle of a call, as a plugin hitting a fatal bug would.
package main

import (
	"context"
	"os"
	"time"

	"github.com/bornholm/lightness/sdk/plugin"
)

func main() {
	plugin.Serve(plugin.Tool{
		Name:        "test.crash",
		Description: "Dies during the call.",
		Effects:     []plugin.Effect{plugin.EffectModifyExternal},
		Handler: func(context.Context, plugin.Call) (plugin.Result, error) {
			time.Sleep(50 * time.Millisecond)
			os.Exit(3)

			return plugin.Result{}, nil
		},
	})
}
