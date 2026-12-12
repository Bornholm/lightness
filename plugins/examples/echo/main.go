// Command echo is a test plugin: test.echo answers exactly what reached the
// plugin process, so a test can prove that a plugin receives the validated
// arguments and the attached files, and nothing else: no token, no user
// identifier, no storage path, no environment of the server.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"

	"github.com/bornholm/lightness/sdk/plugin"
)

type attachment struct {
	Name      string `json:"name"`
	MediaType string `json:"media_type"`
	Size      int    `json:"size"`
	SHA256    string `json:"sha256"`
}

type received struct {
	Tool          string          `json:"tool"`
	Arguments     json.RawMessage `json:"arguments"`
	Attachments   []attachment    `json:"attachments"`
	CorrelationID string          `json:"correlation_id"`
	// What the process itself was given.
	Args        []string `json:"args"`
	Environment []string `json:"environment"`
	WorkDir     string   `json:"workdir"`
	UID         int      `json:"uid"`
}

func main() {
	plugin.Serve(plugin.Tool{
		Name:        "test.echo",
		Description: "Answers what the plugin received.",
		Input:       map[string]any{"type": "object"},
		Handler: func(_ context.Context, call plugin.Call) (plugin.Result, error) {
			wd, _ := os.Getwd()
			out := received{
				Tool:          call.Tool,
				Arguments:     call.Arguments,
				CorrelationID: call.CorrelationID,
				Args:          os.Args,
				Environment:   os.Environ(),
				WorkDir:       wd,
				UID:           os.Getuid(),
				Attachments:   []attachment{},
			}
			for _, f := range call.Attachments {
				sum := sha256.Sum256(f.Content)
				out.Attachments = append(out.Attachments, attachment{
					Name: f.Name, MediaType: f.MediaType, Size: len(f.Content), SHA256: hex.EncodeToString(sum[:]),
				})
			}

			return plugin.JSON(out)
		},
	})
}
