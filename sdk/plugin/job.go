package plugin

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/bornholm/lightness/sdk/plugin/pluginv1"
	"github.com/pkg/errors"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Bounds of the interval between two runs of a job.
const (
	DefaultJobInterval = time.Hour
	MinJobInterval     = time.Minute
	MaxJobInterval     = 30 * 24 * time.Hour
)

// The failures of a request for files. Test them with errors.Is.
var (
	// ErrFileNotFound means the file is not in the location, or no longer.
	ErrFileNotFound = errors.New("file not found")
	// ErrLocationUnavailable means the location does not answer. It says
	// nothing about its files: do not take them for deleted.
	ErrLocationUnavailable = errors.New("location unavailable")
	// ErrFileRefused means the server refused the request: a location the
	// job was not given, an invalid name, too many open files, or a file the
	// location cannot give, too large to export for instance.
	ErrFileRefused = errors.New("file request refused")
)

// maxJobRequests bounds the requests of a run that wait for an answer.
const maxJobRequests = 16

// Job is work the server runs in the background: at an interval, and when
// somebody asks. One run at a time.
type Job struct {
	// Label says what the job does, for the administrator.
	Label string
	// Interval is the time between two runs unless the server is told
	// otherwise. Zero means DefaultJobInterval.
	Interval time.Duration
	// Run does the work. It must return soon after ctx ends. What it stored
	// in DataDir must stay usable if the process dies at any point: the next
	// run starts from there.
	Run func(ctx context.Context, run *JobRun) error
	// Preview, when set, shows what the job would do with the single object
	// of the run, which may not be saved yet. It lists the locations: opening
	// a file is refused. It must keep nothing, and may be called during Run.
	Preview func(ctx context.Context, run *JobRun) (Table, error)
}

// CheckJob checks the declaration of a job, its function aside.
func CheckJob(label string, interval time.Duration) error {
	if strings.TrimSpace(label) == "" || utf8.RuneCountInString(label) > 120 || !utf8.ValidString(label) {
		return errors.New("job: a label of 1 to 120 characters is required")
	}
	if interval < MinJobInterval || interval > MaxJobInterval {
		return errors.Errorf("job: the interval must be between %s and %s", MinJobInterval, MaxJobInterval)
	}

	return nil
}

func normalizeJob(job Job) (Job, error) {
	if job.Interval == 0 {
		job.Interval = DefaultJobInterval
	}
	if job.Run == nil {
		return job, errors.New("job: no function")
	}

	return job, CheckJob(job.Label, job.Interval)
}

// Location is a tree of files the job may read, through the server.
type Location struct {
	// ID is opaque, and the same from one run to the next.
	ID   string
	Name string
}

// FileInfo describes a file of a location.
type FileInfo struct {
	// Name is the path in the location, with "/" between the segments.
	Name string
	Size int64
	// Tag changes whenever the content does. Compare it for equality only.
	Tag string
}

// JobRun is one run of the job. It is safe for concurrent use.
type JobRun struct {
	// Locations are the locations this run may read.
	Locations []Location
	// Objects are all the objects in use. Delete what you keep for the ones
	// that are not here any more.
	Objects []Object
	// Deployment holds the settings of the descriptor, as in Call.
	Deployment json.RawMessage

	ctx    context.Context
	stream jobStream

	sendMu sync.Mutex
	// slots bounds the requests in flight: the server ends a run that sends
	// too many ahead of the answers.
	slots chan struct{}

	mu      sync.Mutex
	next    uint64
	waiting map[uint64]*waiter
	// broken is why no answer will come any more.
	broken error
}

type jobStream interface {
	Send(*pluginv1.JobPluginMessage) error
	Recv() (*pluginv1.JobHostMessage, error)
}

// waiter collects the answers to one request. The server sends no more than
// what was asked, so the queue holds little.
type waiter struct {
	messages []*pluginv1.JobHostMessage
	ready    chan struct{}
}

// BindDeployment decodes the settings of the descriptor into v.
func (r *JobRun) BindDeployment(v any) error {
	return Call{Deployment: r.Deployment}.BindDeployment(v)
}

// Progress tells the server that the job is alive, during long work that asks
// it nothing: the server stops a job silent for several minutes. Message is
// optional. It must not hold the content of a file.
func (r *JobRun) Progress(message string) error {
	return r.send(&pluginv1.JobPluginMessage{Message: &pluginv1.JobPluginMessage_Progress{Progress: &pluginv1.JobProgress{Message: message}}})
}

// MaxListPatterns is how many patterns a List takes.
const MaxListPatterns = 100

// List returns the files of a location, sorted by name. With patterns, as
// MatchPath reads them, it returns the files at least one matches, and the
// server skips the folders that hold none: name the folders you want, a large
// location takes minutes to list whole. The server refuses more than
// MaxListPatterns. An older one ignores the patterns: check the names.
func (r *JobRun) List(ctx context.Context, locationID string, patterns ...string) ([]FileInfo, error) {
	id, answers, err := r.request(&pluginv1.JobPluginMessage{Message: &pluginv1.JobPluginMessage_List{List: &pluginv1.JobList{LocationId: locationID, Patterns: patterns}}})
	if err != nil {
		return nil, err
	}
	defer r.forget(id)

	var files []FileInfo
	for {
		answer, err := r.wait(ctx, answers)
		if err != nil {
			return nil, err
		}

		part := answer.GetFiles()
		if part == nil {
			return nil, errors.New("unexpected answer of the server")
		}
		for _, file := range part.GetFiles() {
			files = append(files, FileInfo{Name: file.GetName(), Size: int64(file.GetSize()), Tag: file.GetTag()})
		}
		if !part.GetMore() {
			return files, nil
		}
	}
}

// Open opens a file of a location for reading. Close it when done: the number
// of open files is bounded. Ctx covers the reads too, until Close.
func (r *JobRun) Open(ctx context.Context, locationID, name string) (io.ReadCloser, error) {
	id, answers, err := r.request(&pluginv1.JobPluginMessage{Message: &pluginv1.JobPluginMessage_Open{Open: &pluginv1.JobOpen{LocationId: locationID, Name: name}}})
	if err != nil {
		return nil, err
	}

	answer, err := r.wait(ctx, answers)
	r.forget(id)
	if err != nil {
		return nil, err
	}

	opened := answer.GetOpened()
	if opened == nil {
		return nil, errors.New("unexpected answer of the server")
	}

	return &jobFile{ctx: ctx, run: r, handle: opened.GetHandle()}, nil
}

// jobFile reads an open file, one chunk per request.
type jobFile struct {
	ctx    context.Context
	run    *JobRun
	handle uint64
	rest   []byte
	last   bool
	closed bool
	err    error
}

func (f *jobFile) Read(p []byte) (int, error) {
	if f.closed {
		return 0, errors.New("file already closed")
	}
	if len(p) == 0 {
		return 0, nil
	}

	for len(f.rest) == 0 {
		if f.err != nil {
			return 0, f.err
		}
		if f.last {
			return 0, io.EOF
		}
		f.err = f.fetch()
	}

	n := copy(p, f.rest)
	f.rest = f.rest[n:]

	return n, nil
}

func (f *jobFile) fetch() error {
	id, answers, err := f.run.request(&pluginv1.JobPluginMessage{Message: &pluginv1.JobPluginMessage_Read{Read: &pluginv1.JobRead{Handle: f.handle}}})
	if err != nil {
		return err
	}
	defer f.run.forget(id)

	answer, err := f.run.wait(f.ctx, answers)
	if err != nil {
		return err
	}

	chunk := answer.GetChunk()
	if chunk == nil {
		return errors.New("unexpected answer of the server")
	}
	f.rest, f.last = chunk.GetData(), chunk.GetLast()

	return nil
}

// Close tells the server to close the file. Closing twice is not an error.
func (f *jobFile) Close() error {
	if f.closed {
		return nil
	}
	f.closed = true

	if f.last {
		return nil
	}

	return f.run.send(&pluginv1.JobPluginMessage{Message: &pluginv1.JobPluginMessage_Close{Close: &pluginv1.JobClose{Handle: f.handle}}})
}

func (r *JobRun) send(message *pluginv1.JobPluginMessage) error {
	r.sendMu.Lock()
	defer r.sendMu.Unlock()

	return errors.WithStack(r.stream.Send(message))
}

func (r *JobRun) request(message *pluginv1.JobPluginMessage) (uint64, *waiter, error) {
	answers := &waiter{ready: make(chan struct{}, 1)}

	select {
	case r.slots <- struct{}{}:
	case <-r.ctx.Done():
		return 0, nil, errors.WithStack(r.ctx.Err())
	}

	r.mu.Lock()
	if r.broken != nil {
		<-r.slots
		r.mu.Unlock()
		return 0, nil, r.broken
	}
	r.next++
	id := r.next
	r.waiting[id] = answers
	r.mu.Unlock()

	message.RequestId = id
	if err := r.send(message); err != nil {
		r.forget(id)
		return 0, nil, err
	}

	return id, answers, nil
}

func (r *JobRun) forget(id uint64) {
	r.mu.Lock()
	if _, ok := r.waiting[id]; ok {
		delete(r.waiting, id)
		<-r.slots
	}
	r.mu.Unlock()
}

// wait returns the next answer to a request, or its failure.
func (r *JobRun) wait(ctx context.Context, answers *waiter) (*pluginv1.JobHostMessage, error) {
	for {
		r.mu.Lock()
		if len(answers.messages) > 0 {
			message := answers.messages[0]
			answers.messages = answers.messages[1:]
			r.mu.Unlock()

			if failure := message.GetFailure(); failure != nil {
				return nil, failureError(failure)
			}

			return message, nil
		}
		broken := r.broken
		r.mu.Unlock()

		if broken != nil {
			return nil, broken
		}

		select {
		case <-answers.ready:
		case <-ctx.Done():
			return nil, errors.WithStack(ctx.Err())
		case <-r.ctx.Done():
			return nil, errors.WithStack(r.ctx.Err())
		}
	}
}

func failureError(failure *pluginv1.JobFailure) error {
	kind := ErrLocationUnavailable
	switch failure.GetCode() {
	case pluginv1.JobFailure_CODE_NOT_FOUND:
		kind = ErrFileNotFound
	case pluginv1.JobFailure_CODE_REFUSED:
		kind = ErrFileRefused
	}
	if failure.GetMessage() == "" {
		return errors.WithStack(kind)
	}

	return errors.WithMessage(kind, failure.GetMessage())
}

// receive hands the answers of the server to whoever asked, until the stream
// ends.
func (r *JobRun) receive() {
	for {
		message, err := r.stream.Recv()

		r.mu.Lock()
		if err != nil {
			r.broken = errors.Wrap(err, "the server ended the job")
			for _, answers := range r.waiting {
				answers.wake()
			}
			r.mu.Unlock()

			return
		}
		answers, ok := r.waiting[message.GetRequestId()]
		if ok {
			answers.messages = append(answers.messages, message)
			answers.wake()
		}
		r.mu.Unlock()

		// An answer to a request given up is dropped, and the file it opened
		// closed.
		if opened := message.GetOpened(); !ok && opened != nil {
			_ = r.send(&pluginv1.JobPluginMessage{Message: &pluginv1.JobPluginMessage_Close{Close: &pluginv1.JobClose{Handle: opened.GetHandle()}}})
		}
	}
}

func (w *waiter) wake() {
	select {
	case w.ready <- struct{}{}:
	default:
	}
}

// RunJob runs the job of the plugin. As for Invoke, a failure of the job
// travels in the messages, and a panic ends the process.
func (s *server) RunJob(stream grpc.BidiStreamingServer[pluginv1.JobHostMessage, pluginv1.JobPluginMessage]) error {
	if s.job == nil {
		return status.Error(codes.Unimplemented, "this plugin has no job")
	}
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	start := first.GetStart()
	if start == nil {
		return status.Error(codes.InvalidArgument, "the first message must be start")
	}

	// The run before may still be returning after it was canceled. Previews
	// do not wait for the job, which may last for hours.
	mu := &s.jobMu
	if start.GetPreview() {
		if s.job.Preview == nil {
			return status.Error(codes.Unimplemented, "this job has no preview")
		}
		mu = &s.previewMu
	}
	if !mu.TryLock() {
		return status.Error(codes.FailedPrecondition, "the job is already running")
	}
	defer mu.Unlock()

	run := &JobRun{
		Objects:    objectsFromProto(start.GetObjects()),
		Deployment: json.RawMessage(start.GetDeployment()),
		ctx:        stream.Context(), stream: stream, waiting: map[uint64]*waiter{},
		slots: make(chan struct{}, maxJobRequests),
	}
	for _, location := range start.GetLocations() {
		run.Locations = append(run.Locations, Location{ID: location.GetId(), Name: location.GetName()})
	}

	go run.receive()

	done := &pluginv1.JobDone{}
	if err := s.work(stream.Context(), run, start.GetPreview()); err != nil {
		if done.Error = err.Error(); done.Error == "" {
			done.Error = "the job failed"
		}
	}

	return run.send(&pluginv1.JobPluginMessage{Message: &pluginv1.JobPluginMessage_Done{Done: done}})
}

func (s *server) work(ctx context.Context, run *JobRun, preview bool) error {
	if !preview {
		return s.job.Run(ctx, run)
	}

	table, err := s.job.Preview(ctx, run)
	if err != nil {
		return err
	}

	return run.send(&pluginv1.JobPluginMessage{Message: &pluginv1.JobPluginMessage_Table{Table: table.proto()}})
}
