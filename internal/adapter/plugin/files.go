package plugin

import (
	"context"
	"io"
	"log/slog"
	"slices"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	supervisor "github.com/bornholm/lightness/internal/plugin"
	sdk "github.com/bornholm/lightness/sdk/plugin"
	"github.com/pkg/errors"
)

// Files serves read-only locations to one run of the job of a plugin.
type Files struct {
	log       *slog.Logger
	locations []model.ReadLocation
	readers   map[string]port.Reader
}

var _ supervisor.JobFiles = (*Files)(nil)

// NewFiles opens the locations for a run. One that cannot be opened, or that
// is disabled, stays in the run and answers that it is unavailable: were it
// left out, the plugin would forget its files.
func NewFiles(ctx context.Context, log *slog.Logger, readers port.ReaderFactory, locations []model.ReadLocation) *Files {
	files := &Files{log: log, locations: locations, readers: map[string]port.Reader{}}

	for i := range locations {
		if !locations[i].Enabled {
			continue
		}

		reader, err := readers.OpenReader(ctx, &locations[i])
		if err != nil {
			files.unavailable(locations[i].ID, err)
			continue
		}
		files.readers[locations[i].ID] = reader
	}

	return files
}

// unavailable logs why a location does not answer: the plugin is not told,
// since the cause may name the address of the storage.
func (f *Files) unavailable(id string, err error) {
	f.log.Warn("read-only location unavailable", "location", id, "reason", err.Error())
}

// Run returns the run of a job that reads these locations.
func (f *Files) Run() supervisor.JobRun {
	run := supervisor.JobRun{Files: f}
	for _, location := range f.locations {
		run.Locations = append(run.Locations, supervisor.JobLocation{ID: location.ID, Name: location.Name})
	}

	return run
}

func (f *Files) reader(id string) (port.Reader, error) {
	reader, ok := f.readers[id]
	if !ok {
		return nil, errors.New("location unavailable")
	}

	return reader, nil
}

// List implements supervisor.JobFiles.
func (f *Files) List(ctx context.Context, locationID string, patterns []string) ([]supervisor.JobFile, error) {
	reader, err := f.reader(locationID)
	if err != nil {
		return nil, err
	}

	objects, err := scan(ctx, reader, patterns)
	if err != nil {
		if ctx.Err() == nil {
			f.unavailable(locationID, err)
		}

		return nil, errors.WithStack(err)
	}

	files := make([]supervisor.JobFile, 0, len(objects))
	for _, object := range objects {
		if len(patterns) > 0 && !matchAny(sdk.MatchPath, patterns, object.Key) {
			continue
		}
		files = append(files, supervisor.JobFile{Name: object.Key, Size: object.Size, Tag: object.Tag})
	}

	return files, nil
}

// scan lists a location, without the folders where no pattern matches.
func scan(ctx context.Context, reader port.Reader, patterns []string) ([]port.ObjectInfo, error) {
	walker, ok := reader.(port.Walker)
	if !ok || len(patterns) == 0 {
		return reader.Scan(ctx, "")
	}

	return walker.Walk(ctx, func(dir string) bool { return matchAny(sdk.MatchUnder, patterns, dir) })
}

func matchAny(match func(pattern, path string) bool, patterns []string, path string) bool {
	return slices.ContainsFunc(patterns, func(pattern string) bool { return match(pattern, path) })
}

// Open implements supervisor.JobFiles.
func (f *Files) Open(ctx context.Context, locationID, name string) (io.ReadCloser, error) {
	reader, err := f.reader(locationID)
	if err != nil {
		return nil, err
	}

	content, err := reader.Read(ctx, name)
	if errors.Is(err, port.ErrNotFound) {
		return nil, errors.WithStack(supervisor.ErrJobFileNotFound)
	}
	if errors.Is(err, port.ErrFileRefused) {
		return nil, errors.WithStack(supervisor.ErrJobFileRefused)
	}

	return content, errors.WithStack(err)
}
