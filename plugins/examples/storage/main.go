// Command storage is a test plugin: test.storage works on files, runs a
// command and holds memory, and reports what its isolation let it do.
package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"github.com/bornholm/lightness/sdk/plugin"
)

// held keeps the memory a call asked for after it ends.
var held [][]byte

func main() {
	plugin.Serve(plugin.Tool{
		Name:        "test.storage",
		Description: "Reads and writes files, runs a command and holds memory.",
		Input: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"write":    map[string]any{"type": "string", "description": "Name of a file to write in the data directory."},
				"content":  map[string]any{"type": "string"},
				"write_at": map[string]any{"type": "string", "description": "Absolute path of a file to write."},
				"read":     map[string]any{"type": "string", "description": "Absolute path, or name in the data directory."},
				"run":      map[string]any{"type": "string", "description": "Absolute path of a command."},
				"hold_mib": map[string]any{"type": "integer"},
			},
			"additionalProperties": false,
		},
		Handler: handle,
	})
}

func handle(_ context.Context, call plugin.Call) (plugin.Result, error) {
	var args struct {
		Write   string `json:"write"`
		Content string `json:"content"`
		WriteAt string `json:"write_at"`
		Read    string `json:"read"`
		Run     string `json:"run"`
		HoldMiB int    `json:"hold_mib"`
	}
	if err := call.Bind(&args); err != nil {
		return plugin.Result{}, err
	}

	out := map[string]any{"data_dir": plugin.DataDir()}
	note := func(key string, err error) {
		if err != nil {
			out[key] = err.Error()
		}
	}

	if args.Write != "" {
		note("write_error", os.WriteFile(filepath.Join(plugin.DataDir(), args.Write), []byte(args.Content), 0o600))
	}

	if args.WriteAt != "" {
		note("write_at_error", os.WriteFile(args.WriteAt, []byte(args.Content), 0o600))
	}

	if args.Read != "" {
		path := args.Read
		if !filepath.IsAbs(path) {
			path = filepath.Join(plugin.DataDir(), path)
		}
		data, err := os.ReadFile(path)
		note("read_error", err)
		out["read"] = string(data)
	}

	if args.Run != "" {
		data, err := exec.Command(args.Run).CombinedOutput()
		note("run_error", err)
		out["run"] = string(data)
	}

	for range args.HoldMiB {
		block := make([]byte, 1<<20)
		for i := 0; i < len(block); i += 4096 {
			block[i] = 1
		}
		held = append(held, block)
	}

	var cpu syscall.Rlimit
	note("rlimit_error", syscall.Getrlimit(syscall.RLIMIT_CPU, &cpu))
	out["cpu_seconds"] = cpu.Max

	// The system call returns 20 minus the nice value.
	priority, err := syscall.Getpriority(syscall.PRIO_PROCESS, 0)
	note("priority_error", err)
	out["nice"] = 20 - priority

	return plugin.JSON(out)
}
