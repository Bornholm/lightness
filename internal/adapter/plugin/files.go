package plugin

import (
	"context"
	"io"
	"log/slog"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	supervisor "github.com/bornholm/lightness/internal/plugin"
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
func (f *Files) List(ctx context.Context, locationID string) ([]supervisor.JobFile, error) {
	reader, err := f.reader(locationID)
	if err != nil {
		return nil, err
	}

	objects, err := reader.Scan(ctx, "")
	if err != nil {
		if ctx.Err() == nil {
			f.unavailable(locationID, err)
		}

		return nil, errors.WithStack(err)
	}

	files := make([]supervisor.JobFile, 0, len(objects))
	for _, object := range objects {
		files = append(files, supervisor.JobFile{Name: object.Key, Size: object.Size, Tag: object.Tag})
	}

	return files, nil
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

	return content, errors.WithStack(err)
}
