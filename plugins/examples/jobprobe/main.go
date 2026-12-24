// Command jobprobe is a test plugin whose job misbehaves as the settings of
// its descriptor say.
package main

import (
	"context"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bornholm/lightness/sdk/plugin"
	"github.com/pkg/errors"
)

func main() {
	plugin.ServePlugin(plugin.Plugin{
		Tools: []plugin.Tool{{
			Name: "test.alive", Description: "Answers.",
			Handler: func(context.Context, plugin.Call) (plugin.Result, error) { return plugin.Text("alive"), nil },
		}},
		Objects: []plugin.ObjectType{{
			ID: "thing", Label: "Chose", Plural: "Choses", Scopes: []plugin.ObjectScope{plugin.ScopeInstance},
			Fields: []plugin.ObjectField{{Name: "text", Label: "Texte", Type: plugin.FieldString}},
		}},
		Job: &plugin.Job{Label: "Test", Run: run, Preview: preview},
	})
}

func run(ctx context.Context, job *plugin.JobRun) error {
	var settings struct {
		Mode string `json:"mode"`
	}
	if err := job.BindDeployment(&settings); err != nil {
		return err
	}

	switch settings.Mode {
	case "fail":
		return errors.New("nothing to do here")
	case "crash":
		os.Exit(3)
	case "silent", "deaf":
		if settings.Mode == "deaf" {
			ctx = context.Background()
		}
		<-ctx.Done()
		return ctx.Err()
	case "progress":
		for range 10 {
			time.Sleep(100 * time.Millisecond)
			if err := job.Progress("still here"); err != nil {
				return err
			}
		}
		return nil
	case "report":
		return report(job)
	case "refused":
		return refused(ctx, job)
	case "chatty":
		go func() {
			for ctx.Err() == nil && job.Progress("") == nil {
				time.Sleep(20 * time.Millisecond)
			}
		}()
		return parallel(ctx, job)
	case "parallel":
		return parallel(ctx, job)
	}

	return errors.Errorf("unknown mode %q", settings.Mode)
}

// report says more than it should.
func report(job *plugin.JobRun) error {
	if len(job.Objects) != 1 || job.Objects[0].Confirmed != "clé-1" {
		return errors.Errorf("objects = %+v", job.Objects)
	}
	var limits struct {
		Files int `json:"files"`
	}
	if err := job.Objects[0].BindSettings(&limits); err != nil || limits.Files != 3 || job.Objects[0].Group != "g1" {
		return errors.Errorf("group %q, settings %+v, %v", job.Objects[0].Group, limits, err)
	}

	counters := make([]plugin.Counter, 50)
	for _, id := range []string{"o1", "other"} {
		if err := job.Report(id, plugin.Report{
			State: plugin.StateWarning, Message: strings.Repeat("é", 5000), Counters: counters,
			Confirmation: &plugin.Confirmation{Key: "clé-2", Message: "Retirer 12 fichiers ?"},
		}); err != nil {
			return err
		}
	}

	return job.Report("o1", plugin.Report{State: plugin.StateReady})
}

// preview tries to read a file, and shows too much.
func preview(ctx context.Context, job *plugin.JobRun) (plugin.Table, error) {
	result := "read"
	if _, err := job.Open(ctx, job.Locations[0].ID, "a.txt"); errors.Is(err, plugin.ErrFileRefused) {
		result = "refused"
	}

	table := plugin.Table{Columns: make([]string, 20)}
	for range 2000 {
		table.Rows = append(table.Rows, []string{result})
	}

	return table, nil
}

// refused asks for what the job was not given.
func refused(ctx context.Context, job *plugin.JobRun) error {
	if _, err := job.List(ctx, "other"); !errors.Is(err, plugin.ErrFileRefused) {
		return errors.Errorf("list of another location: %v", err)
	}
	if _, err := job.Open(ctx, "other", "a.txt"); !errors.Is(err, plugin.ErrFileRefused) {
		return errors.Errorf("file of another location: %v", err)
	}

	location := job.Locations[0].ID
	if _, err := job.List(ctx, location, "../**"); !errors.Is(err, plugin.ErrFileRefused) {
		return errors.Errorf("invalid pattern: %v", err)
	}
	if _, err := job.List(ctx, location, make([]string, plugin.MaxListPatterns+1)...); !errors.Is(err, plugin.ErrFileRefused) {
		return errors.Errorf("too many patterns: %v", err)
	}

	for _, name := range []string{"../a.txt", "/etc/passwd", "a/../../b", "", "a//b", "./a.txt", `..\a.txt`, "a\x00"} {
		if _, err := job.Open(ctx, location, name); !errors.Is(err, plugin.ErrFileRefused) {
			return errors.Errorf("name %q: %v", name, err)
		}
	}
	if _, err := job.Open(ctx, location, "absent.txt"); !errors.Is(err, plugin.ErrFileNotFound) {
		return errors.Errorf("absent file: %v", err)
	}

	var open []io.Closer
	for i := 0; ; i++ {
		file, err := job.Open(ctx, location, "a.txt")
		if errors.Is(err, plugin.ErrFileRefused) {
			break
		}
		if err != nil || i > 100 {
			return errors.Errorf("%d files open: %v", i, err)
		}
		open = append(open, file)
	}
	for _, file := range open {
		_ = file.Close()
	}

	// The places are free again, soon.
	for range 100 {
		file, err := job.Open(ctx, location, "a.txt")
		if err == nil {
			return file.Close()
		}
		time.Sleep(10 * time.Millisecond)
	}

	return errors.New("closing the files freed no place")
}

// parallel reads many files at once, and checks what it reads.
func parallel(ctx context.Context, job *plugin.JobRun) error {
	files, err := job.List(ctx, job.Locations[0].ID)
	if err != nil {
		return err
	}

	if len(files) > 0 {
		one, err := job.List(ctx, job.Locations[0].ID, files[0].Name)
		if err != nil || len(one) != 1 || one[0] != files[0] {
			return errors.Errorf("one pattern: %d files, %v", len(one), err)
		}
	}

	var wg sync.WaitGroup
	failures := make(chan error, len(files))
	slots := make(chan struct{}, 12)

	for _, info := range files {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()

			file, err := job.Open(ctx, job.Locations[0].ID, info.Name)
			if err != nil {
				failures <- err
				return
			}
			defer file.Close()

			data, err := io.ReadAll(file)
			if err != nil {
				failures <- err
				return
			}
			// Each file repeats the last digit of its size.
			for _, b := range data {
				if string(b) != strconv.Itoa(len(data)%10) {
					failures <- errors.Errorf("%s: the content of another file", info.Name)
					return
				}
			}
			if int64(len(data)) != info.Size {
				failures <- errors.Errorf("%s: %d bytes of %d", info.Name, len(data), info.Size)
			}
		}()
	}

	wg.Wait()
	close(failures)

	return <-failures
}
