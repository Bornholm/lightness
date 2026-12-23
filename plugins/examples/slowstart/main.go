// Command slowstart is a test plugin that holds 200 MiB, then takes a few
// seconds, before it describes itself.
package main

import (
	"context"
	"runtime"
	"time"

	"github.com/bornholm/lightness/sdk/plugin"
)

func main() {
	block := make([]byte, 200<<20)
	for i := 0; i < len(block); i += 4096 {
		block[i] = 1
	}

	time.Sleep(4 * time.Second)

	plugin.Serve(plugin.Tool{
		Name:        "test.slow_start",
		Description: "Says that the plugin started.",
		Handler: func(context.Context, plugin.Call) (plugin.Result, error) {
			return plugin.Text("started"), nil
		},
	})
	runtime.KeepAlive(block)
}
