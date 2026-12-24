package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/bornholm/lightness/sdk/plugin"
	"github.com/pkg/errors"
)

// memoryFiles is a JobFiles in memory.
type memoryFiles struct {
	mu        sync.Mutex
	locations map[string]map[string][]byte
	down      map[string]bool
	asked     []string
	open      atomic.Int32
	delay     time.Duration
	stuck     chan struct{}
}

func (m *memoryFiles) wait(ctx context.Context) error {
	if m.delay == 0 {
		return nil
	}
	select {
	case <-time.After(m.delay):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *memoryFiles) List(ctx context.Context, location string, patterns []string) ([]JobFile, error) {
	if err := m.wait(ctx); err != nil {
		return nil, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	m.asked = append(m.asked, location)
	if m.down[location] {
		return nil, errors.New("dial tcp storage.internal: connection refused")
	}

	var files []JobFile
	for name, data := range m.locations[location] {
		if len(patterns) > 0 && !slices.ContainsFunc(patterns, func(p string) bool { return sdk.MatchPath(p, name) }) {
			continue
		}
		files = append(files, JobFile{Name: name, Size: int64(len(data)), Tag: strconv.Itoa(len(data))})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })

	return files, nil
}

type countedReader struct {
	io.Reader
	open *atomic.Int32
}

func (r countedReader) Close() error { r.open.Add(-1); return nil }

// stuckReader never answers, whatever happens to its context.
type stuckReader struct{ release chan struct{} }

func (r stuckReader) Read([]byte) (int, error) { <-r.release; return 0, io.EOF }
func (r stuckReader) Close() error             { return nil }

func (m *memoryFiles) Open(_ context.Context, location, name string) (io.ReadCloser, error) {
	if m.stuck != nil {
		return stuckReader{m.stuck}, nil
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	m.asked = append(m.asked, location+":"+name)
	data, ok := m.locations[location][name]
	if !ok {
		return nil, errors.WithStack(ErrJobFileNotFound)
	}
	m.open.Add(1)

	return countedReader{Reader: bytes.NewReader(data), open: &m.open}, nil
}

func inventorySpec(t *testing.T) pluginSpec {
	return pluginSpec{id: "inventory", binary: "inventory", extra: fmt.Sprintf(`"data_dir": %q`, filepath.Join(t.TempDir(), "data"))}
}

// StartInventory gives the example plugin to the tests outside the package,
// which may import the adapters.
func StartInventory(t *testing.T) *Supervisor { return start(t, Options{}, inventorySpec(t)).sup }

type counted struct {
	Name       string         `json:"name"`
	Files      int            `json:"files"`
	Bytes      int            `json:"bytes"`
	Extensions map[string]int `json:"extensions"`
}

// anInventory is an object of the example plugin.
func anInventory(id, name, location string) Object {
	return Object{ID: id, Type: "inventory", Name: name, Values: json.RawMessage(fmt.Sprintf(`{"location": %q, "include": ["**"]}`, location))}
}

func readInventory(t *testing.T, sup *Supervisor, objects ...Object) map[string]counted {
	t.Helper()

	res, err := sup.Invoke(context.Background(), Call{Tool: "files.inventory", Objects: objects})
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Inventories map[string]counted `json:"inventories"`
	}
	if err := json.Unmarshal(res.JSON, &out); err != nil {
		t.Fatal(err)
	}

	return out.Inventories
}

func TestJobReadsItsLocations(t *testing.T) {
	t.Parallel()

	e := start(t, Options{}, inventorySpec(t))
	st := pluginStatus(t, e.sup, "inventory")
	if st.State != StateReady || st.Job == nil || st.Job.Interval != time.Hour || st.Job.Label == "" {
		t.Fatalf("status = %s (%s), job %+v", st.State, st.Reason, st.Job)
	}

	big := bytes.Repeat([]byte("x"), 3*jobChunkBytes+17)
	files := &memoryFiles{locations: map[string]map[string][]byte{
		"l1": {"Devis/été.ODT": big, "notes.md": []byte("abc"), "exact.bin": big[:jobChunkBytes], "vide.md": nil, "../dehors.md": []byte("never listed")},
		"l2": {},
		"l3": {"secret.md": []byte("not given to the run")},
	}, down: map[string]bool{}}
	for i := range 2*jobPageFiles + 5 {
		files.locations["l2"][fmt.Sprintf("f%05d.txt", i)] = []byte("1")
	}

	one, two := anInventory("o1", "Partage", "l1"), anInventory("o2", "Lot", "l2")
	reports := map[string]sdk.Report{}
	run := JobRun{
		Files: files, Locations: []JobLocation{{ID: "l1"}, {ID: "l2"}}, Objects: []Object{one, two},
		Report: func(id string, report sdk.Report) { reports[id] = report },
	}
	if err := e.sup.RunJob(context.Background(), "inventory", run); err != nil {
		t.Fatal(err)
	}

	if report := reports["o1"]; report.State != sdk.StateReady || len(report.Counters) != 2 || report.Counters[0].Value != 4 || !report.Counters[1].Bytes {
		t.Errorf("report = %+v", report)
	}

	got := readInventory(t, e.sup, one, two)
	if len(got) != 2 {
		t.Fatalf("locations = %v", got)
	}
	if l1 := got["o1"]; l1.Name != "Partage" || l1.Files != 4 || l1.Bytes != len(big)+3+jobChunkBytes || l1.Extensions[".odt"] != 1 || l1.Extensions[".md"] != 2 {
		t.Errorf("l1 = %+v", l1)
	}
	if l2 := got["o2"]; l2.Files != 2*jobPageFiles+5 {
		t.Errorf("l2 = %+v", l2)
	}
	if n := files.open.Load(); n != 0 {
		t.Errorf("%d files left open", n)
	}
	for _, asked := range files.asked {
		if strings.HasPrefix(asked, "l3") || strings.Contains(asked, "..") {
			t.Errorf("the storage was asked for %s", asked)
		}
	}

	// A location that does not answer keeps its count, one no longer given
	// loses it.
	files.down["l1"] = true
	run.Locations, run.Objects = run.Locations[:1], run.Objects[:1]
	if err := e.sup.RunJob(context.Background(), "inventory", run); err != nil {
		t.Fatal(err)
	}
	if got := readInventory(t, e.sup, one, two); len(got) != 1 || got["o1"].Files != 4 {
		t.Errorf("after the outage: %v", got)
	}
	if report := reports["o1"]; report.State != sdk.StateWarning || report.Message == "" {
		t.Errorf("report = %+v", report)
	}

	// The caller gets nothing beyond the objects given, and no call without
	// one.
	if got := readInventory(t, e.sup, two); len(got) != 0 {
		t.Errorf("another object: %v", got)
	}
	_, err := e.sup.Invoke(context.Background(), Call{Tool: "files.inventory"})
	_ = callError(t, err, ErrRefused)
	two.Type = "other"
	_, err = e.sup.Invoke(context.Background(), Call{Tool: "files.inventory", Objects: []Object{two}})
	_ = callError(t, err, ErrRefused)

	if logs := e.logs.String(); strings.Contains(logs, "été") || strings.Contains(logs, "notes.md") {
		t.Error("the logs name the files")
	}
}

func probe(t *testing.T, opts Options, mode string) *env {
	return start(t, opts, pluginSpec{id: "jobprobe", binary: "jobprobe", extra: fmt.Sprintf(`"settings": {"mode": %q}`, mode)})
}

func oneLocation(files map[string][]byte) JobRun {
	return JobRun{Files: &memoryFiles{locations: map[string]map[string][]byte{"here": files, "other": {"a.txt": []byte("hidden")}}}, Locations: []JobLocation{{ID: "here"}}}
}

func TestJobIsRefusedWhatItWasNotGiven(t *testing.T) {
	t.Parallel()

	run := oneLocation(map[string][]byte{"a.txt": []byte("a")})
	if err := probe(t, Options{}, "refused").sup.RunJob(context.Background(), "jobprobe", run); err != nil {
		t.Error(err)
	}

	files := run.Files.(*memoryFiles)
	if n := files.open.Load(); n != 0 {
		t.Errorf("%d files left open", n)
	}
	for _, asked := range files.asked {
		if asked != "here:a.txt" && asked != "here:absent.txt" {
			t.Errorf("the storage was asked for %q", asked)
		}
	}
}

func TestJobReadsInParallel(t *testing.T) {
	t.Parallel()

	files := map[string][]byte{}
	for i := range 60 {
		size := i * 40_001
		files[fmt.Sprintf("f%02d", i)] = bytes.Repeat([]byte(strconv.Itoa(size%10)), size)
	}
	if err := probe(t, Options{}, "parallel").sup.RunJob(context.Background(), "jobprobe", oneLocation(files)); err != nil {
		t.Error(err)
	}
}

func jobError(t *testing.T, err, kind error) *CallError {
	t.Helper()

	ce := callError(t, err, kind)
	if ce.Plugin != "jobprobe" || !strings.Contains(ce.Error(), "job of the plugin jobprobe") {
		t.Errorf("error = %v", ce)
	}

	return ce
}

func TestJobFailures(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	e := probe(t, Options{}, "fail")
	if ce := jobError(t, e.sup.RunJob(ctx, "jobprobe", oneLocation(nil)), ErrJobFailed); ce.Message != "nothing to do here" {
		t.Errorf("message = %q", ce.Message)
	}
	if st := pluginStatus(t, e.sup, "jobprobe"); st.State != StateReady {
		t.Errorf("a failed job took the plugin down: %s", st.Reason)
	}
	if strings.Contains(e.logs.String(), "nothing to do here") {
		t.Error("the message of the plugin was logged")
	}

	e = probe(t, Options{}, "crash")
	if ce := jobError(t, e.sup.RunJob(ctx, "jobprobe", oneLocation(nil)), ErrCrashed); ce.IncidentID == "" {
		t.Error("no incident")
	}

	e = start(t, Options{}, pluginSpec{id: "counter", binary: "counter"})
	_ = callError(t, e.sup.RunJob(ctx, "counter", oneLocation(nil)), ErrNoJob)
	_ = callError(t, e.sup.RunJob(ctx, "absent", oneLocation(nil)), ErrNoJob)
}

func TestSilentJobIsStopped(t *testing.T) {
	t.Parallel()

	e := probe(t, Options{JobSilence: 300 * time.Millisecond}, "silent")
	if ce := jobError(t, e.sup.RunJob(context.Background(), "jobprobe", oneLocation(nil)), ErrCrashed); !strings.Contains(ce.Message, "no sign of life") {
		t.Errorf("message = %q", ce.Message)
	}

	// Saying something is enough.
	e = probe(t, Options{JobSilence: 400 * time.Millisecond}, "progress")
	if err := e.sup.RunJob(context.Background(), "jobprobe", oneLocation(nil)); err != nil {
		t.Error(err)
	}

	// So is waiting for the server.
	// The answer comes after a period of silence, and before the storage is
	// taken for stuck, after three.
	e = probe(t, Options{JobSilence: 400 * time.Millisecond}, "parallel")
	run := oneLocation(map[string][]byte{"a": []byte("1")})
	run.Files.(*memoryFiles).delay = 600 * time.Millisecond
	if err := e.sup.RunJob(context.Background(), "jobprobe", run); err != nil {
		t.Error(err)
	}
}

func TestStuckStorageDoesNotHoldTheNextRuns(t *testing.T) {
	t.Parallel()

	// A plugin that keeps talking does not hide it.
	for _, mode := range []string{"parallel", "chatty"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			stuckStorage(t, mode)
		})
	}
}

func stuckStorage(t *testing.T, mode string) {
	e := probe(t, Options{JobSilence: 100 * time.Millisecond, JobStop: 200 * time.Millisecond}, mode)
	run := oneLocation(map[string][]byte{"a": []byte("1")})
	files := run.Files.(*memoryFiles)
	files.stuck = make(chan struct{})

	if ce := jobError(t, e.sup.RunJob(context.Background(), "jobprobe", run), ErrJobFailed); !strings.Contains(ce.Message, "did not answer") {
		t.Errorf("message = %q", ce.Message)
	}
	healthy := JobRun{Locations: []JobLocation{{ID: "healthy"}}, Files: &memoryFiles{locations: map[string]map[string][]byte{"healthy": {"a": []byte("1")}}}}
	if err := e.sup.RunJob(context.Background(), "jobprobe", healthy); err != nil {
		t.Errorf("the next run, on another location: %v", err)
	}

	// The stuck location is unavailable at once, and is asked for nothing.
	again := oneLocation(map[string][]byte{"a": []byte("1")})
	if ce := jobError(t, e.sup.RunJob(context.Background(), "jobprobe", again), ErrJobFailed); !strings.Contains(ce.Message, "location unavailable") {
		t.Errorf("message = %q", ce.Message)
	}
	if asked := again.Files.(*memoryFiles).asked; len(asked) != 0 {
		t.Errorf("the stuck location was asked for %v", asked)
	}

	// Until its request ends.
	close(files.stuck)
	waitFor(t, func() bool { return !e.sup.find("jobprobe").stuck.has("here") })
	if err := e.sup.RunJob(context.Background(), "jobprobe", again); err != nil {
		t.Errorf("once it answers again: %v", err)
	}
	if st := pluginStatus(t, e.sup, "jobprobe"); st.IncidentID != "" {
		t.Errorf("the plugin was blamed: %s", st.Reason)
	}
}

// TestReleaseClosesIdleFiles leaves one file idle and one in use.
func TestReleaseClosesIdleFiles(t *testing.T) {
	files := &memoryFiles{locations: map[string]map[string][]byte{"here": {"a": []byte("a")}, "nfs": {"b": []byte("b")}}}
	stuck := &stuckLocations{}
	session := newJobSession(JobRun{Files: files, Locations: []JobLocation{{ID: "here"}, {ID: "nfs"}}}, stuck)

	session.openFile(context.Background(), "here", "a")
	files.stuck = make(chan struct{})
	busy := session.openFile(context.Background(), "nfs", "b").GetOpened().GetHandle()
	done := make(chan struct{})
	go func() { defer close(done); session.read(busy) }()
	waitFor(t, func() bool { session.mu.Lock(); defer session.mu.Unlock(); return session.busy["nfs"] == 1 })

	if left := session.release(); len(left) != 1 || left[0] != "nfs" || !stuck.has("nfs") || stuck.has("here") {
		t.Errorf("left = %v, stuck = %v", left, stuck.count)
	}
	if n := files.open.Load(); n != 0 {
		t.Errorf("the idle file stays open: %d", n)
	}
	if session.openFile(context.Background(), "here", "a").GetFailure() == nil {
		t.Error("a file was opened after the run")
	}

	// A request that comes late does not count, nor clears the mark.
	if err := session.use("nfs", func() error { return nil }); !errors.Is(err, errStillStuck) || !stuck.has("nfs") {
		t.Errorf("a late request: %v, stuck = %v", err, stuck.count)
	}

	close(files.stuck)
	<-done
	if stuck.has("nfs") {
		t.Error("still stuck")
	}
}

func TestFileTag(t *testing.T) {
	long := strings.Repeat("x", 5000)
	if fileTag("abc") != "abc" || len(fileTag(long)) > maxFileTag || fileTag(long) == fileTag(long+"y") || fileTag("\xff") == fileTag("\xfe") {
		t.Error("tags are not bounded or not told apart")
	}
}

func TestJobOfARefusedPlugin(t *testing.T) {
	e := start(t, Options{}, pluginSpec{id: "jobprobe", binary: "jobprobe", sha256: strings.Repeat("ab", 32)})
	_ = jobError(t, e.sup.RunJob(context.Background(), "jobprobe", oneLocation(nil)), ErrUnavailable)
}

func TestOneRunAtATimeAndCancel(t *testing.T) {
	t.Parallel()

	e := probe(t, Options{}, "silent")
	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() { first <- e.sup.RunJob(ctx, "jobprobe", oneLocation(nil)) }()

	waitFor(t, func() bool { return len(e.logs.records("plugin job started")) == 1 })
	_ = jobError(t, e.sup.RunJob(context.Background(), "jobprobe", oneLocation(nil)), ErrJobRunning)

	// The tools answer during a run.
	if _, err := e.sup.Invoke(context.Background(), Call{Tool: "test.alive"}); err != nil {
		t.Error(err)
	}

	cancel()
	_ = jobError(t, <-first, ErrCanceled)
	if st := pluginStatus(t, e.sup, "jobprobe"); st.State != StateReady {
		t.Errorf("canceling took the plugin down: %s", st.Reason)
	}

	// The next run starts although the first may still be ending.
	ctx, cancel = context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	_ = jobError(t, e.sup.RunJob(ctx, "jobprobe", oneLocation(nil)), ErrCanceled)
}

func TestRunThatIgnoresItsEndIsKilled(t *testing.T) {
	t.Parallel()

	e := probe(t, Options{JobStop: 500 * time.Millisecond}, "deaf")
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_ = jobError(t, e.sup.RunJob(ctx, "jobprobe", oneLocation(nil)), ErrCanceled)

	if ce := jobError(t, e.sup.RunJob(context.Background(), "jobprobe", oneLocation(nil)), ErrCrashed); !strings.Contains(ce.Message, "did not stop") {
		t.Errorf("message = %q", ce.Message)
	}
}

func waitFor(t *testing.T, condition func() bool) {
	t.Helper()

	for deadline := time.Now().Add(10 * time.Second); !condition(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
	}
}

func TestPreview(t *testing.T) {
	t.Parallel()

	e := start(t, Options{}, inventorySpec(t))
	if st := pluginStatus(t, e.sup, "inventory"); !st.Job.Preview || len(st.Objects) != 1 || st.Objects[0].ID != "inventory" || st.Tools[0].ObjectType != "inventory" {
		t.Fatalf("status = %+v", st)
	}

	files := &memoryFiles{locations: map[string]map[string][]byte{"l1": {"a.md": []byte("abc"), "x/b.md": nil, "c.txt": nil}}}
	object := anInventory("", "Essai", "l1")
	object.Values = json.RawMessage(`{"location": "l1", "include": ["**/*.md"]}`)
	run := JobRun{Files: files, Locations: []JobLocation{{ID: "l1"}}, Objects: []Object{object}}

	table, err := e.sup.PreviewJob(context.Background(), "inventory", run)
	if err != nil {
		t.Fatal(err)
	}
	if len(table.Rows) != 2 || table.Rows[0][0] != "a.md" || table.Rows[0][1] != "3" || table.Message != "2 fichiers retenus sur 3." {
		t.Errorf("table = %+v", table)
	}
	if got := readInventory(t, e.sup, object); len(got) != 0 {
		t.Errorf("the preview kept something: %v", got)
	}

	// A preview is about one object, of a type of the plugin.
	for _, objects := range [][]Object{nil, {object, object}, {{ID: "o", Type: "other"}}} {
		_, err := e.sup.PreviewJob(context.Background(), "inventory", JobRun{Files: files, Objects: objects})
		_ = callError(t, err, ErrRefused)
	}

	// No preview without a job.
	e = start(t, Options{}, pluginSpec{id: "counter", binary: "counter"})
	_, err = e.sup.PreviewJob(context.Background(), "counter", oneLocation(nil))
	_ = callError(t, err, ErrNoJob)
}

func TestReportsAreCheckedAndPreviewsReadNothing(t *testing.T) {
	t.Parallel()

	e := start(t, Options{}, pluginSpec{id: "jobprobe", binary: "jobprobe", extra: `"settings": {"mode": "report"}`})
	run := oneLocation(map[string][]byte{"a.txt": []byte("a")})
	run.Objects = []Object{{ID: "o1", Type: "thing", Name: "Un", Values: json.RawMessage(`{"text":"x"}`), Confirmed: "clé-1", Group: "g1", Settings: json.RawMessage(`{"files":3}`)}}
	var got []string
	run.Report = func(id string, report sdk.Report) {
		if id != "o1" || len(report.Counters) > maxReportCounters || len([]rune(report.Message)) > maxReportRunes {
			t.Errorf("report of %s = %+v", id, report)
		}
		line := string(report.State)
		if report.Confirmation != nil {
			line += " " + report.Confirmation.Key
		}
		got = append(got, line)
	}
	if err := e.sup.RunJob(context.Background(), "jobprobe", run); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "warning clé-2,ready" {
		t.Errorf("reports = %v", got)
	}

	// The preview goes on while the job runs.
	silent := start(t, Options{}, pluginSpec{id: "jobprobe", binary: "jobprobe", extra: `"settings": {"mode": "silent"}`})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- silent.sup.RunJob(ctx, "jobprobe", run) }()
	waitFor(t, func() bool { return len(silent.logs.records("plugin job started")) == 1 })
	table, err := silent.sup.PreviewJob(context.Background(), "jobprobe", run)
	cancel()
	_ = jobError(t, <-done, ErrCanceled)
	if err != nil {
		t.Fatal(err)
	}
	if len(table.Columns) != maxTableColumns || len(table.Rows) != maxTableRows || len(table.Rows[0]) != maxTableColumns || table.Rows[0][0] != "refused" {
		t.Errorf("table = %d columns, %d rows, %v", len(table.Columns), len(table.Rows), table.Rows[0])
	}
}
