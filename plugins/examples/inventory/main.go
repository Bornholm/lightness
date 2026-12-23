// Command inventory is an example of a plugin with a background job, built
// with the SDK alone. Its job counts the files of each location by extension
// and adds up their real sizes. files.inventory gives the last count.
package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/bornholm/lightness/sdk/plugin"
	"github.com/pkg/errors"
)

// count is what the job knows of one location.
type count struct {
	Name       string         `json:"name"`
	Files      int            `json:"files"`
	Bytes      int64          `json:"bytes"`
	Extensions map[string]int `json:"extensions"`
	// Seen is when the location last answered.
	Seen time.Time `json:"seen"`
}

func main() {
	plugin.ServePlugin(plugin.Plugin{
		Tools: []plugin.Tool{{
			Name:        "files.inventory",
			Description: "Gives the number of files and the bytes of each location, by extension, as of the last count.",
			Effects:     []plugin.Effect{plugin.EffectRead},
			Handler: func(context.Context, plugin.Call) (plugin.Result, error) {
				counts, err := load()
				if err != nil {
					return plugin.Result{}, err
				}

				return plugin.JSON(map[string]any{"locations": counts})
			},
		}},
		Job: &plugin.Job{Label: "Compter les fichiers des emplacements", Run: run},
	})
}

func run(ctx context.Context, job *plugin.JobRun) error {
	before, err := load()
	if err != nil {
		return err
	}

	// A location the job no longer gets is forgotten: only those of this run
	// are kept.
	after := map[string]count{}

	for _, location := range job.Locations {
		counted, err := inventory(ctx, job, location)
		if errors.Is(err, plugin.ErrLocationUnavailable) {
			// The last count stays true as far as anybody can tell.
			if old, ok := before[location.ID]; ok {
				after[location.ID] = old
			}

			continue
		}
		if err != nil {
			return err
		}

		after[location.ID] = counted
	}

	return save(after)
}

func inventory(ctx context.Context, job *plugin.JobRun, location plugin.Location) (count, error) {
	files, err := job.List(ctx, location.ID)
	if err != nil {
		return count{}, err
	}

	counted := count{Name: location.Name, Extensions: map[string]int{}, Seen: time.Now()}

	for _, file := range files {
		size, err := measure(ctx, job, location.ID, file.Name)
		if errors.Is(err, plugin.ErrFileNotFound) {
			// Removed since the list.
			continue
		}
		if err != nil {
			return count{}, err
		}

		counted.Files++
		counted.Bytes += size
		counted.Extensions[strings.ToLower(path.Ext(file.Name))]++
	}

	return counted, nil
}

func measure(ctx context.Context, job *plugin.JobRun, location, name string) (int64, error) {
	file, err := job.Open(ctx, location, name)
	if err != nil {
		return 0, err
	}
	defer file.Close()

	return io.Copy(io.Discard, file)
}

func store() (string, error) {
	if plugin.DataDir() == "" {
		return "", errors.New("this plugin needs data_dir in its descriptor")
	}

	return filepath.Join(plugin.DataDir(), "inventory.json"), nil
}

func load() (map[string]count, error) {
	name, err := store()
	if err != nil {
		return nil, err
	}

	counts := map[string]count{}

	data, err := os.ReadFile(name)
	if os.IsNotExist(err) {
		return counts, nil
	}
	if err != nil {
		return nil, errors.WithStack(err)
	}

	return counts, errors.Wrap(json.Unmarshal(data, &counts), "read the last count")
}

// save replaces the file in one step, so that a plugin stopped at any point
// leaves the count before or the count after.
func save(counts map[string]count) error {
	name, err := store()
	if err != nil {
		return err
	}

	data, err := json.Marshal(counts)
	if err != nil {
		return errors.WithStack(err)
	}

	if err := os.WriteFile(name+".new", data, 0o600); err != nil {
		return errors.WithStack(err)
	}

	return errors.WithStack(os.Rename(name+".new", name))
}
