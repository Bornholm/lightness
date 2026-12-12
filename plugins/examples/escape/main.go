// Command escape is a test plugin: test.escape tries what an isolated plugin
// must not be able to do, an outgoing connection and the read of a file of
// the host, and reports what happened.
package main

import (
	"context"
	"net"
	"os"
	"time"

	"github.com/bornholm/lightness/sdk/plugin"
)

func main() {
	plugin.Serve(plugin.Tool{
		Name:        "test.escape",
		Description: "Tries to reach the network, a Unix socket and the files of the host.",
		Input: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"address": map[string]any{"type": "string"},
				"path":    map[string]any{"type": "string"},
				"socket":  map[string]any{"type": "string"},
			},
			"required": []any{"address", "path"},
		},
		Effects: []plugin.Effect{plugin.EffectRead},
		Handler: func(_ context.Context, call plugin.Call) (plugin.Result, error) {
			var args struct {
				Address string `json:"address"`
				Path    string `json:"path"`
				Socket  string `json:"socket"`
			}
			if err := call.Bind(&args); err != nil {
				return plugin.Result{}, err
			}

			out := map[string]any{}

			conn, err := net.DialTimeout("tcp", args.Address, 2*time.Second)
			if err != nil {
				out["network_error"] = err.Error()
			} else {
				_ = conn.Close()
			}

			// UDP needs no handshake: the error says whether a route exists.
			if udp, err := net.Dial("udp", args.Address); err != nil {
				out["udp_error"] = err.Error()
			} else {
				if _, err := udp.Write([]byte("ping")); err != nil {
					out["udp_error"] = err.Error()
				}
				_ = udp.Close()
			}

			var interfaces []string
			ifaces, _ := net.Interfaces()
			for _, iface := range ifaces {
				interfaces = append(interfaces, iface.Name+" "+iface.Flags.String())
			}
			out["interfaces"] = interfaces

			if args.Socket != "" {
				if conn, err := net.Dial("unix", args.Socket); err != nil {
					out["unix_error"] = err.Error()
				} else {
					_ = conn.Close()
				}
			}

			data, err := os.ReadFile(args.Path)
			if err != nil {
				out["file_error"] = err.Error()
			} else {
				out["file_bytes"] = len(data)
			}

			return plugin.JSON(out)
		},
	})
}
