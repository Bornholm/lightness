// Command netprobe is a test plugin with network access: test.netprobe
// tries the connections a test names, plain and through the dialer of the
// SDK, and the sockets the isolation still refuses, and reports what
// happened with what the plugin received from its descriptor.
package main

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"time"

	"golang.org/x/sys/unix"

	"github.com/bornholm/lightness/sdk/plugin"
)

func errorOf(err error) string {
	if err == nil {
		return ""
	}

	return err.Error()
}

func main() {
	plugin.Serve(plugin.Tool{
		Name:        "test.netprobe",
		Description: "Tries the network as a plugin with network access.",
		Input: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"allowed":   map[string]any{"type": "string"},
				"other":     map[string]any{"type": "string"},
				"guarded":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"socket":    map[string]any{"type": "string"},
				"host_file": map[string]any{"type": "string"},
			},
		},
		Effects: []plugin.Effect{plugin.EffectRead},
		Handler: func(ctx context.Context, call plugin.Call) (plugin.Result, error) {
			var args struct {
				Allowed  string   `json:"allowed"`
				Other    string   `json:"other"`
				Guarded  []string `json:"guarded"`
				Socket   string   `json:"socket"`
				HostFile string   `json:"host_file"`
			}
			if err := call.Bind(&args); err != nil {
				return plugin.Result{}, err
			}

			dial := func(address string) string {
				conn, err := net.DialTimeout("tcp", address, 2*time.Second)
				if err == nil {
					_ = conn.Close()
				}

				return errorOf(err)
			}

			guarded := map[string]string{}
			for _, address := range args.Guarded {
				conn, err := call.Dialer().DialContext(ctx, "tcp", address)
				if err == nil {
					_ = conn.Close()
				}
				guarded[address] = errorOf(err)
			}

			out := map[string]any{
				"allowed_error": dial(args.Allowed),
				"other_error":   dial(args.Other),
				"guarded":       guarded,
				"allowed_hosts": call.AllowedHosts,
				"deployment":    json.RawMessage(call.Deployment),
			}

			if fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_DGRAM, 0); err != nil {
				out["datagram_error"] = err.Error()
			} else {
				_ = unix.Close(fd)
			}

			if fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM, 0); err != nil {
				out["udp_error"] = err.Error()
			} else {
				_ = unix.Close(fd)
			}

			// MPTCP and SCTP are streams, out of reach of the ports of
			// Landlock. 262 is IPPROTO_MPTCP.
			for name, protocol := range map[string]int{"mptcp_error": 262, "sctp_error": unix.IPPROTO_SCTP} {
				if fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM, protocol); err != nil {
					out[name] = err.Error()
				} else {
					_ = unix.Close(fd)
				}
			}

			if fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM, unix.IPPROTO_TCP); err != nil {
				out["tcp_error"] = err.Error()
			} else {
				_ = unix.Close(fd)
			}

			if fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW, unix.NETLINK_ROUTE); err != nil {
				out["netlink_error"] = err.Error()
			} else {
				_ = unix.Close(fd)
			}

			if args.Socket != "" {
				conn, err := net.Dial("unix", args.Socket)
				if err == nil {
					_ = conn.Close()
				}
				out["unix_error"] = errorOf(err)
			}

			_, err := os.ReadFile("/etc/resolv.conf")
			out["resolv_error"] = errorOf(err)

			if args.HostFile != "" {
				_, err := os.ReadFile(args.HostFile)
				out["file_error"] = errorOf(err)
			}

			return plugin.JSON(out)
		},
	})
}
