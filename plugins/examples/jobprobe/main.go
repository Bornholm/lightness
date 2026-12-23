// Command jobprobe is a test plugin whose job misbehaves as the settings of
// its descriptor say.
package main

import (
	"context"
	"io"
	"os"
	"strconv"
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
		Job: &plugin.Job{Label: "Test", Run: run},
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

// refused asks for what the job was not given.
func refused(ctx context.Context, job *plugin.JobRun) error {
	if _, err := job.List(ctx, "other"); !errors.Is(err, plugin.ErrFileRefused) {
		return errors.Errorf("list of another location: %v", err)
	}
	if _, err := job.Open(ctx, "other", "a.txt"); !errors.Is(err, plugin.ErrFileRefused) {
		return errors.Errorf("file of another location: %v", err)
	}

	location := job.Locations[0].ID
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
