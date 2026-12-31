package plugin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	sdk "github.com/bornholm/lightness/sdk/plugin"
	"github.com/bornholm/lightness/sdk/plugin/pluginv1"
	"github.com/bornholm/lightness/sdk/plugin/settings"
	"github.com/pkg/errors"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	// jobChunkBytes is the most one answer to a read holds.
	jobChunkBytes = 512 << 10
	// jobPageFiles is how many files one part of a listing holds. With names
	// of 1 KiB and tags of 256 bytes at most, a part stays below the message
	// limit of the plugin, 2 MiB.
	jobPageFiles = 1000
	// maxFileTag is the longest tag sent as it is. A longer one is hashed.
	maxFileTag = 256
	// maxJobStalls is how many times JobSilence may go by without one answer
	// to the requests of the plugin, whatever it says meanwhile. Past it, a
	// storage is taken for stuck: with the default, the run and the next ones
	// wait for 30 minutes. It also bounds one listing, which may take long.
	maxJobStalls = 3
	// maxJobWorkers is how many requests of one run are served at a time.
	maxJobWorkers = 4
	// maxJobPending is how many a plugin may send ahead of the answers.
	maxJobPending = 64
	// maxJobFiles is how many files one run may hold open.
	maxJobFiles = 16
	// maxFileName is the longest name of a file a plugin may ask for.
	maxFileName = 1024
)

// The failures a JobFiles reports. Every other error counts as an unavailable
// location.
var ErrJobFileNotFound = errors.New("file not found")

// ErrJobFileRefused is returned by JobFiles for a file the location cannot
// give while it works for the others.
var ErrJobFileRefused = errors.New("file refused")

// JobInfo is the job a plugin declares.
type JobInfo struct {
	Label    string
	Interval time.Duration
	// Preview tells whether the job can preview an object.
	Preview bool
}

// JobLocation is a location a run may read. ID is opaque to the plugin and
// must be the same from one run to the next.
type JobLocation struct {
	ID   string
	Name string
}

// JobFile describes a file of a location.
type JobFile struct {
	Name string
	Size int64
	Tag  string
}

// JobFiles reads the locations of a run. The supervisor calls it only with
// the locations of that run, and with names that stay under their root. Its
// methods are called from several goroutines.
type JobFiles interface {
	// List returns the files at least one of the patterns matches, or every
	// file without patterns.
	List(ctx context.Context, locationID string, patterns []string) ([]JobFile, error)
	// Open returns ErrJobFileNotFound for a file that is not there, and
	// ErrJobFileRefused for one that alone cannot be read. The end
	// of ctx ends the reads of the file where the storage allows it: a read
	// of a network disk that hangs cannot be interrupted.
	Open(ctx context.Context, locationID, name string) (io.ReadCloser, error)
}

// JobRun is what one run of a job gets.
type JobRun struct {
	Locations []JobLocation
	Files     JobFiles
	// Objects are all the objects in use.
	Objects []Object
	// Report receives the state of an object of the run, checked and bounded.
	// It is called from one goroutine, before RunJob returns.
	Report func(objectID string, report sdk.Report)
}

// checkJob checks what Describe says of the job.
func checkJob(job *pluginv1.Job) (*JobInfo, error) {
	if job == nil {
		return nil, nil
	}

	info := &JobInfo{Label: job.GetLabel(), Interval: time.Duration(job.GetIntervalSeconds()) * time.Second, Preview: job.GetPreview()}

	return info, errors.WithStack(sdk.CheckJob(info.Label, info.Interval))
}

// RunJob runs the job of a plugin and returns once it ended. Canceling ctx
// asks the plugin to stop. A run does not take a slot of the calls to the
// tools of the plugin. Every error is a *CallError.
func (s *Supervisor) RunJob(ctx context.Context, pluginID string, run JobRun) error {
	return s.runJob(ctx, pluginID, run, nil)
}

// PreviewJob asks the job of a plugin what it would do with the single object
// of run. It may take place during a run.
func (s *Supervisor) PreviewJob(ctx context.Context, pluginID string, run JobRun) (sdk.Table, error) {
	var table sdk.Table
	err := s.runJob(ctx, pluginID, run, &table)

	return table, err
}

// runJob runs the job, or previews it when table is set.
func (s *Supervisor) runJob(ctx context.Context, pluginID string, run JobRun, table *sdk.Table) error {
	fail := func(kind error, message string) *CallError {
		return &CallError{Kind: kind, Plugin: pluginID, Message: message}
	}

	p := s.find(pluginID)
	if p == nil {
		return fail(ErrNoJob, "")
	}

	mu := &p.jobMu
	if table != nil {
		mu = &p.previewMu
	}
	if !mu.TryLock() {
		return fail(ErrJobRunning, "")
	}
	defer mu.Unlock()

	_, pc, client, err := s.ready(ctx, p, "")
	if err != nil {
		return err
	}

	p.mu.Lock()
	declared := p.job != nil && (table == nil || p.job.Preview)
	types := map[string]bool{}
	for _, t := range p.objects {
		types[t.ID] = true
	}
	p.mu.Unlock()
	if !declared {
		return fail(ErrNoJob, "")
	}

	for _, object := range run.Objects {
		if !types[object.Type] {
			return fail(ErrRefused, "the plugin declares no object of the type "+object.Type)
		}
	}
	if table != nil && len(run.Objects) != 1 {
		return fail(ErrRefused, "a preview is about one object")
	}

	objects, size := objectsToProto(run.Objects)
	if size > sdk.MaxObjectsBytes {
		return fail(ErrRefused, "the objects are too large to send to the plugin")
	}

	log := s.log.With("plugin", pluginID, "preview", table != nil)
	log.Info("plugin job started", "locations", len(run.Locations))
	started := time.Now()

	err = s.attemptJob(ctx, p, pc, run, objects, table)

	if err == nil {
		log.Info("plugin job done", "duration", time.Since(started))
		return nil
	}

	if errors.Is(err, errStuckStorage) && ctx.Err() == nil {
		log.Warn("plugin job stopped", "reason", err.Error(), "duration", time.Since(started))
		return fail(ErrJobFailed, err.Error())
	}

	var silent *silentJob
	var failed *failedJob

	switch {
	case ctx.Err() != nil:
		log.Info("plugin job canceled", "duration", time.Since(started))
		return fail(ErrCanceled, "")
	case errors.As(err, &failed):
		// The message comes from the plugin and may quote a file: the
		// caller decides who reads it, the log does not.
		log.Warn("plugin job failed", "duration", time.Since(started))
		return fail(ErrJobFailed, failed.message)
	case errors.As(err, &silent):
		incident, _ := s.crashed(p, client, err.Error(), err, false)
		e := fail(ErrCrashed, err.Error())
		e.IncidentID = incident

		return e
	}

	cause := reasonCrashed
	switch status.Code(err) {
	case codes.FailedPrecondition:
		cause = "the job did not stop after it was canceled"
	case codes.Unimplemented:
		return fail(ErrNoJob, "the plugin does not run the job it declared")
	}

	incident, reason := s.crashed(p, client, cause, err, false)
	message := "the plugin stopped during the job"
	if reason != reasonCrashed {
		message += ": " + reason
	}
	e := fail(ErrCrashed, message)
	e.IncidentID = incident

	return e
}

// attemptJob serves one run. A run canceled just before may still be ending in
// the plugin, which then refuses the next one: it gets some time to finish.
func (s *Supervisor) attemptJob(ctx context.Context, p *proc, pc pluginv1.PluginClient, run JobRun, objects []*pluginv1.Object, table *sdk.Table) error {
	deadline := time.Now().Add(s.opts.JobStop)

	for {
		session := newJobSession(run, &p.stuck)
		session.objects, session.table = objects, table
		err := s.serveJob(ctx, p, pc, session)

		if status.Code(errors.Cause(err)) != codes.FailedPrecondition || time.Now().After(deadline) {
			return errors.Cause(err)
		}

		select {
		case <-time.After(100 * time.Millisecond):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (s *Supervisor) find(id string) *proc {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if s.closed {
		return nil
	}
	for _, p := range s.procs {
		if p.desc.ID == id && p.loadErr == nil {
			return p
		}
	}

	return nil
}

// errStuckStorage ends a run whose requests are no longer answered: the fault
// is not the one of the plugin.
var errStuckStorage = errors.New("a location did not answer")

// silentJob is a job stopped because it gave no sign of life.
type silentJob struct{ after time.Duration }

func (e *silentJob) Error() string {
	return "the job gave no sign of life for " + e.after.String()
}

// failedJob is a job that ended on its own error.
type failedJob struct{ message string }

func (e *failedJob) Error() string { return "the job failed" }

// serveJob opens the stream, answers the requests of the plugin and returns
// when the job ended.
func (s *Supervisor) serveJob(ctx context.Context, p *proc, pc pluginv1.PluginClient, session *jobSession) error {
	// The deadline of the caller stays here. gRPC would hand it to the plugin,
	// which could reach it first and pass for a crash.
	parent := ctx
	ctx, cancel := context.WithCancel(context.WithoutCancel(parent))
	defer cancel()
	defer context.AfterFunc(parent, cancel)()

	stream, err := pc.RunJob(ctx, grpc.MaxCallSendMsgSize(sdk.MaxObjectsBytes+sdk.MaxContextBytes+(2<<20)))
	if err != nil {
		return errors.WithStack(err)
	}

	var sendMu sync.Mutex
	send := func(id uint64, message *pluginv1.JobHostMessage) error {
		message.RequestId = id

		sendMu.Lock()
		defer sendMu.Unlock()

		return stream.Send(message)
	}

	start := &pluginv1.JobStart{Deployment: p.desc.deployment, Objects: session.objects, Preview: session.table != nil}
	for _, location := range session.run.Locations {
		start.Locations = append(start.Locations, &pluginv1.JobLocation{Id: location.ID, Name: location.Name})
	}
	if err := send(0, &pluginv1.JobHostMessage{Message: &pluginv1.JobHostMessage_Start{Start: start}}); err != nil {
		// The reason is in the answer.
		_, err = stream.Recv()
		return errors.WithStack(err)
	}

	type received struct {
		message *pluginv1.JobPluginMessage
		err     error
	}
	incoming := make(chan received)
	go func() {
		for {
			message, err := stream.Recv()
			select {
			case incoming <- received{message, err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()

	// The requests are served aside, so that a slow location does not hide
	// that the plugin is alive. The run waits for them to end, unless a
	// storage is stuck: it would hold back every run after this one.
	var requests sync.WaitGroup
	defer func() {
		cancel()

		ended := make(chan struct{})
		go func() {
			requests.Wait()
			session.close()
			close(ended)
		}()

		select {
		case <-ended:
		case <-time.After(s.opts.JobStop):
			s.log.Error("plugin job left requests behind in locations that do not answer: the next runs do without them until they do",
				"plugin", p.desc.ID, "locations", session.release())
		}
	}()

	slots := make(chan struct{}, maxJobWorkers)
	answered := make(chan struct{}, maxJobPending)
	pending := 0

	silence := time.NewTimer(s.opts.JobSilence)
	defer silence.Stop()

	// Runs only while a request waits.
	stall := time.NewTimer(maxJobStalls * s.opts.JobSilence)
	stall.Stop()
	defer stall.Stop()

	for {
		select {
		case <-ctx.Done():
			return errors.WithStack(ctx.Err())

		case <-silence.C:
			// A plugin that waits for the host is not silent.
			if pending == 0 {
				return &silentJob{after: s.opts.JobSilence}
			}
			silence.Reset(s.opts.JobSilence)

		case <-stall.C:
			return errStuckStorage

		case <-answered:
			if pending--; pending > 0 {
				stall.Reset(maxJobStalls * s.opts.JobSilence)
			} else {
				stall.Stop()
			}
			silence.Reset(s.opts.JobSilence)

		case in := <-incoming:
			if errors.Is(in.err, io.EOF) {
				return errors.New("the plugin ended the job without saying so")
			}
			if in.err != nil {
				return in.err
			}
			silence.Reset(s.opts.JobSilence)

			message := in.message
			switch body := message.GetMessage().(type) {
			case *pluginv1.JobPluginMessage_Done:
				if text := body.Done.GetError(); text != "" {
					return &failedJob{message: short(text, maxReportRunes)}
				}

				return nil

			case *pluginv1.JobPluginMessage_Progress:
				// The sign of life is enough.

			case *pluginv1.JobPluginMessage_Report:
				session.report(body.Report)

			case *pluginv1.JobPluginMessage_Table:
				if session.table != nil {
					*session.table = readTable(body.Table)
				}

			case *pluginv1.JobPluginMessage_Close:
				// A read of the same file may be in progress.
				requests.Add(1)
				go func() {
					defer requests.Done()
					session.closeFile(body.Close.GetHandle())
				}()

			default:
				if pending >= maxJobPending {
					return errors.New("the job sent too many requests at once")
				}
				if pending++; pending == 1 {
					stall.Reset(maxJobStalls * s.opts.JobSilence)
				}

				requests.Add(1)
				go func() {
					defer requests.Done()

					select {
					case slots <- struct{}{}:
						defer func() { <-slots }()
					case <-ctx.Done():
						return
					}

					session.answer(ctx, message, func(answer *pluginv1.JobHostMessage) error {
						return send(message.GetRequestId(), answer)
					})
					answered <- struct{}{}
				}()
			}
		}
	}
}

// jobSession is the access of one run to the files.
type jobSession struct {
	run     JobRun
	allowed map[string]bool
	objects []*pluginv1.Object
	// table is where a preview goes, nil for a run.
	table *sdk.Table

	mu     sync.Mutex
	next   uint64
	open   map[uint64]*openFile
	closed bool
	// busy counts the requests in progress by location. Once the run gave up
	// on them, left is set and they count in stuck.
	busy  map[string]int
	left  bool
	stuck *stuckLocations
}

// stuckLocations counts the requests that outlived their run, by location. A
// location with one is unavailable to the next runs: asking it again would
// hold them too, and leave one more request behind.
type stuckLocations struct {
	mu    sync.Mutex
	count map[string]int
}

func (l *stuckLocations) add(location string, n int) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.count == nil {
		l.count = map[string]int{}
	}
	if l.count[location] += n; l.count[location] <= 0 {
		delete(l.count, location)
	}
}

func (l *stuckLocations) has(location string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.count[location] > 0
}

var errStillStuck = errors.New("a former request of this location has not ended")

// use calls f, which asks a location of the storage.
func (j *jobSession) use(location string, f func() error) error {
	// Under one lock, so that release counts every request there is, and none
	// starts after it.
	j.mu.Lock()
	if j.left || j.stuck.has(location) {
		j.mu.Unlock()
		return errStillStuck
	}
	j.busy[location]++
	j.mu.Unlock()

	defer func() {
		j.mu.Lock()
		defer j.mu.Unlock()

		j.busy[location]--
		if j.left {
			j.stuck.add(location, -1)
		}
	}()

	return f()
}

type openFile struct {
	location string

	mu     sync.Mutex
	reader io.ReadCloser
}

func newJobSession(run JobRun, stuck *stuckLocations) *jobSession {
	session := &jobSession{run: run, stuck: stuck, busy: map[string]int{}, allowed: map[string]bool{}, open: map[uint64]*openFile{}}
	for _, location := range run.Locations {
		session.allowed[location.ID] = true
	}

	return session
}

func failure(code pluginv1.JobFailure_Code, message string) *pluginv1.JobHostMessage {
	return &pluginv1.JobHostMessage{Message: &pluginv1.JobHostMessage_Failure{Failure: &pluginv1.JobFailure{Code: code, Message: message}}}
}

func refused(message string) *pluginv1.JobHostMessage {
	return failure(pluginv1.JobFailure_CODE_REFUSED, message)
}

// unavailable hides the cause: it may name the address of the storage.
func unavailable(err error) *pluginv1.JobHostMessage {
	if errors.Is(err, ErrJobFileNotFound) {
		return failure(pluginv1.JobFailure_CODE_NOT_FOUND, "")
	}
	if errors.Is(err, ErrJobFileRefused) {
		return refused("")
	}

	return failure(pluginv1.JobFailure_CODE_UNAVAILABLE, "")
}

// answer serves one request. A failure to send ends the stream, which the
// loop of the job sees by itself.
func (j *jobSession) answer(ctx context.Context, message *pluginv1.JobPluginMessage, send func(*pluginv1.JobHostMessage) error) {
	switch body := message.GetMessage().(type) {
	case *pluginv1.JobPluginMessage_List:
		j.list(ctx, body.List.GetLocationId(), body.List.GetPatterns(), send)
	case *pluginv1.JobPluginMessage_Open:
		_ = send(j.openFile(ctx, body.Open.GetLocationId(), body.Open.GetName()))
	case *pluginv1.JobPluginMessage_Read:
		_ = send(j.read(body.Read.GetHandle()))
	default:
		_ = send(refused("unknown request"))
	}
}

func (j *jobSession) list(ctx context.Context, location string, patterns []string, send func(*pluginv1.JobHostMessage) error) {
	if !j.allowed[location] {
		_ = send(refused("this run does not have this location"))
		return
	}
	if len(patterns) > sdk.MaxListPatterns {
		_ = send(refused("too many patterns"))
		return
	}
	for _, pattern := range patterns {
		if settings.CheckPathPattern(pattern) != nil {
			_ = send(refused("invalid pattern"))
			return
		}
	}

	var files []JobFile
	err := j.use(location, func() (err error) {
		files, err = j.run.Files.List(ctx, location, patterns)
		return err
	})
	if err != nil {
		_ = send(unavailable(err))
		return
	}

	page := &pluginv1.JobFiles{}
	for _, file := range files {
		// A name the plugin could not ask for is not worth listing.
		if !validFileName(file.Name) {
			continue
		}

		if len(page.Files) == jobPageFiles {
			page.More = true
			if send(&pluginv1.JobHostMessage{Message: &pluginv1.JobHostMessage_Files{Files: page}}) != nil {
				return
			}
			page = &pluginv1.JobFiles{}
		}
		page.Files = append(page.Files, &pluginv1.JobFile{Name: file.Name, Size: uint64(max(file.Size, 0)), Tag: fileTag(file.Tag)})
	}

	_ = send(&pluginv1.JobHostMessage{Message: &pluginv1.JobHostMessage_Files{Files: page}})
}

// fileTag bounds a tag and keeps it different from any other.
func fileTag(tag string) string {
	if len(tag) <= maxFileTag && utf8.ValidString(tag) {
		return tag
	}

	sum := sha256.Sum256([]byte(tag))

	return "sha256:" + hex.EncodeToString(sum[:])
}

// validFileName refuses what could leave the root of a location. The
// connectors check their keys too.
func validFileName(name string) bool {
	if name == "" || len(name) > maxFileName || !utf8.ValidString(name) || strings.Contains(name, `\`) {
		return false
	}

	for _, c := range name {
		if c < 0x20 || c == 0x7f {
			return false
		}
	}

	for _, segment := range strings.Split(name, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
	}

	return true
}

func (j *jobSession) openFile(ctx context.Context, location, name string) *pluginv1.JobHostMessage {
	if !j.allowed[location] {
		return refused("this run does not have this location")
	}
	if !validFileName(name) {
		return refused("invalid file name")
	}
	if j.table != nil {
		return refused("a preview reads no file")
	}

	// The place is taken before the file is opened, so that requests served
	// together cannot go over the limit.
	file := &openFile{location: location}
	file.mu.Lock()
	defer file.mu.Unlock()

	j.mu.Lock()
	if j.closed || len(j.open) >= maxJobFiles {
		j.mu.Unlock()
		return refused("too many open files")
	}
	j.next++
	handle := j.next
	j.open[handle] = file
	j.mu.Unlock()

	err := j.use(location, func() (err error) {
		file.reader, err = j.run.Files.Open(ctx, location, name)
		return err
	})
	if err != nil {
		file.reader = nil

		j.mu.Lock()
		delete(j.open, handle)
		j.mu.Unlock()

		return unavailable(err)
	}

	return &pluginv1.JobHostMessage{Message: &pluginv1.JobHostMessage_Opened{Opened: &pluginv1.JobOpened{Handle: handle}}}
}

func (j *jobSession) read(handle uint64) *pluginv1.JobHostMessage {
	j.mu.Lock()
	file, ok := j.open[handle]
	j.mu.Unlock()
	if !ok {
		return refused("this file is not open")
	}

	file.mu.Lock()
	if file.reader == nil {
		file.mu.Unlock()
		return refused("this file is not open")
	}
	data := make([]byte, jobChunkBytes)
	n := 0
	err := j.use(file.location, func() (err error) {
		n, err = io.ReadFull(file.reader, data)
		return err
	})
	file.mu.Unlock()

	last := errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
	if err != nil {
		j.closeFile(handle)
	}
	if err != nil && !last {
		return unavailable(err)
	}

	return &pluginv1.JobHostMessage{Message: &pluginv1.JobHostMessage_Chunk{Chunk: &pluginv1.JobChunk{Data: data[:n], Last: last}}}
}

func (j *jobSession) closeFile(handle uint64) {
	j.mu.Lock()
	file, ok := j.open[handle]
	delete(j.open, handle)
	j.mu.Unlock()

	if ok {
		file.close()
	}
}

func (f *openFile) close() {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.reader != nil {
		_ = f.reader.Close()
		f.reader = nil
	}
}

// release gives up on the requests in progress: it closes the files they do
// not use, leaves the others to close, and returns the locations they wait
// for.
func (j *jobSession) release() []string {
	j.mu.Lock()
	defer j.mu.Unlock()

	j.closed, j.left = true, true

	var locations []string
	for location, n := range j.busy {
		if n > 0 {
			locations = append(locations, location)
			j.stuck.add(location, n)
		}
	}
	sort.Strings(locations)

	for handle, file := range j.open {
		if !file.mu.TryLock() {
			continue
		}
		if file.reader != nil {
			_ = file.reader.Close()
			file.reader = nil
		}
		file.mu.Unlock()
		delete(j.open, handle)
	}

	return locations
}

// close releases the files the plugin left open.
func (j *jobSession) close() {
	j.mu.Lock()
	open := j.open
	j.open, j.closed = map[uint64]*openFile{}, true
	j.mu.Unlock()

	for _, file := range open {
		file.close()
	}
}
