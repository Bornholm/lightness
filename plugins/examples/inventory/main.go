// Command inventory is an example of a plugin with objects and a background
// job, built with the SDK alone. An inventory names a location and the files to
// count there. The job counts them by extension and adds up their real sizes.
// files.inventory gives the last count of the inventories the caller may use.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bornholm/lightness/sdk/plugin"
	"github.com/pkg/errors"
)

// count is what the job knows of one inventory.
type count struct {
	Name       string         `json:"name"`
	Files      int            `json:"files"`
	Bytes      int64          `json:"bytes"`
	Extensions map[string]int `json:"extensions"`
	// Seen is when the location last answered.
	Seen time.Time `json:"seen"`
}

// rules are the values of an inventory.
type rules struct {
	Location string   `json:"location"`
	Include  []string `json:"include"`
}

func (r rules) keep(name string) bool {
	return slices.ContainsFunc(r.Include, func(pattern string) bool { return plugin.MatchPath(pattern, name) })
}

func main() {
	plugin.ServePlugin(plugin.Plugin{
		Objects: []plugin.ObjectType{{
			ID: "inventory", Label: "Inventaire", Plural: "Inventaires",
			Description:  "Compte les fichiers d'un emplacement, par extension.",
			Scopes:       []plugin.ObjectScope{plugin.ScopeInstance, plugin.ScopePersonal},
			ShareWarning: "Les rôles choisis verront combien de fichiers contient l'emplacement.",
			Fields: []plugin.ObjectField{
				{Name: "location", Label: "Emplacement", Type: plugin.FieldLocation, Required: true},
				{Name: "include", Label: "Fichiers à compter", Type: plugin.FieldPatterns, Required: true, Default: []string{"**"},
					Help: "Un motif par ligne, par exemple Projets/** ou **/*.pdf."},
			},
		}},
		Tools: []plugin.Tool{{
			Name:        "files.inventory",
			Description: "Gives the number of files and the bytes of each inventory, by extension, as of the last count.",
			Effects:     []plugin.Effect{plugin.EffectRead},
			ObjectType:  "inventory",
			Handler:     answer,
		}},
		Job: &plugin.Job{Label: "Compter les fichiers des inventaires", Run: run, Preview: preview},
	})
}

func answer(_ context.Context, call plugin.Call) (plugin.Result, error) {
	counts, err := load()
	if err != nil {
		return plugin.Result{}, err
	}

	// Only what the caller may use.
	allowed := map[string]count{}
	for _, object := range call.Objects {
		if counted, ok := counts[object.ID]; ok {
			allowed[object.ID] = counted
		}
	}

	return plugin.JSON(map[string]any{"inventories": allowed})
}

func run(ctx context.Context, job *plugin.JobRun) error {
	before, err := load()
	if err != nil {
		return err
	}

	// An inventory the job no longer gets is forgotten: only those of this
	// run are kept.
	after := map[string]count{}

	for _, object := range job.Objects {
		counted, err := inventory(ctx, job, object)
		if errors.Is(err, plugin.ErrLocationUnavailable) {
			// The last count stays true as far as anybody can tell.
			message := "L'emplacement ne répond pas."
			if old, ok := before[object.ID]; ok {
				after[object.ID] = old
				message += " Le dernier compte est gardé."
			}
			if err := job.Report(object.ID, plugin.Report{State: plugin.StateWarning, Message: message}); err != nil {
				return err
			}

			continue
		}
		if err != nil {
			return err
		}

		after[object.ID] = counted
		if err := job.Report(object.ID, plugin.Report{State: plugin.StateReady, Counters: []plugin.Counter{
			{Label: "Fichiers", Value: int64(counted.Files)}, {Label: "Taille", Value: counted.Bytes, Bytes: true},
		}}); err != nil {
			return err
		}
	}

	return save(after)
}

func inventory(ctx context.Context, job *plugin.JobRun, object plugin.Object) (count, error) {
	var rules rules
	if err := object.Bind(&rules); err != nil {
		return count{}, err
	}

	files, err := job.List(ctx, rules.Location)
	if err != nil {
		return count{}, err
	}

	counted := count{Name: object.Name, Extensions: map[string]int{}, Seen: time.Now()}

	for _, file := range files {
		if !rules.keep(file.Name) {
			continue
		}

		size, err := measure(ctx, job, rules.Location, file.Name)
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

// previewRows is how many files a preview shows.
const previewRows = 20

func preview(ctx context.Context, job *plugin.JobRun) (plugin.Table, error) {
	var rules rules
	if err := job.Objects[0].Bind(&rules); err != nil {
		return plugin.Table{}, err
	}

	files, err := job.List(ctx, rules.Location)
	if err != nil {
		return plugin.Table{}, err
	}

	table := plugin.Table{Columns: []string{"Fichier", "Octets"}}
	kept := 0
	for _, file := range files {
		if !rules.keep(file.Name) {
			continue
		}
		if kept++; kept <= previewRows {
			table.Rows = append(table.Rows, []string{file.Name, strconv.FormatInt(file.Size, 10)})
		}
	}
	table.Message = fmt.Sprintf("%d fichiers retenus sur %d.", kept, len(files))

	return table, nil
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
