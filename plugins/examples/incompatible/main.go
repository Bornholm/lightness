// Command incompatible is a test plugin that speaks a contract version the
// server does not know. The server must refuse it during the handshake.
package main

import (
	"context"

	"github.com/bornholm/lightness/sdk/plugin"
)

func main() {
	handshake := plugin.Handshake
	handshake.ProtocolVersion = plugin.ContractVersion + 41

	plugin.ServeConfig(handshake, []plugin.Tool{{
		Name:        "test.future",
		Description: "A tool of a future contract.",
		Handler: func(context.Context, plugin.Call) (plugin.Result, error) {
			return plugin.Text("unreachable"), nil
		},
	}})
}
