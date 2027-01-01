//go:build linux

package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type storageReport struct {
	DataDir      string `json:"data_dir"`
	WriteError   string `json:"write_error"`
	WriteAtError string `json:"write_at_error"`
	Read         string `json:"read"`
	ReadError    string `json:"read_error"`
	Run          string `json:"run"`
	RunError     string `json:"run_error"`
	CPUSeconds   uint64 `json:"cpu_seconds"`
	Nice         int    `json:"nice"`
}

func storageCall(t *testing.T, sup *Supervisor, args map[string]any) storageReport {
	t.Helper()

	data, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}

	res, err := sup.Invoke(context.Background(), Call{Tool: "test.storage", Arguments: data})
	if err != nil {
		t.Fatal(err)
	}

	var report storageReport
	if err := json.Unmarshal(res.JSON, &report); err != nil {
		t.Fatal(err)
	}

	return report
}

func requireIsolation(t *testing.T) {
	t.Helper()

	if err := isolationAvailable(t); err != nil {
		t.Skipf("isolation not available here: %v", err)
	}
}

func TestDataDirOutlivesTheProcess(t *testing.T) {
	t.Parallel()

	data := filepath.Join(t.TempDir(), "data")
	spec := pluginSpec{id: "storage", binary: "storage", extra: fmt.Sprintf(`"data_dir": %q`, data)}

	first := start(t, Options{}, spec)
	report := storageCall(t, first.sup, map[string]any{"write": "kept", "content": "still here"})
	if report.DataDir != data || report.WriteError != "" {
		t.Fatalf("report = %+v", report)
	}
	if info, err := os.Stat(data); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("data directory: %v, %v", info, err)
	}
	_ = first.sup.Close()

	second := start(t, Options{}, spec)
	if report := storageCall(t, second.sup, map[string]any{"read": "kept"}); report.Read != "still here" {
		t.Errorf("after a restart: %+v", report)
	}

	if left, _ := filepath.Glob(filepath.Join(data, ".lightness-probe-*")); len(left) > 0 {
		t.Errorf("probe files left: %v", left)
	}
}

func TestReadOnlyPaths(t *testing.T) {
	t.Parallel()

	requireIsolation(t)

	dir := t.TempDir()
	for name, mode := range map[string]os.FileMode{"model": 0o600, "secret": 0o600, "tool": 0o700, "hidden-tool": 0o700} {
		content := "content of " + name
		if mode == 0o700 {
			content = "#!/bin/sh\necho ran\n"
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}

	path := func(name string) string { return filepath.Join(dir, name) }
	// A script needs its shell: the dynamic libraries are allowed already.
	e := start(t, Options{}, pluginSpec{id: "storage", binary: "storage",
		extra: fmt.Sprintf(`"data_dir": %q, "read_only": [%q, %q, "/bin/sh", "/nonexistent/model", "/nonexistent/extra"], "optional": {"/nonexistent/extra/": " Works without. ", "/bin/sh": "No shell."}`, path("data"), path("model"), path("tool"))})

	st := pluginStatus(t, e.sup, "storage")
	if st.State != StateReady || len(st.Missing) != 1 || st.Missing[0] != "/nonexistent/model" {
		t.Fatalf("status = %s (%s), missing %v", st.State, st.Reason, st.Missing)
	}
	if len(st.Absent) != 1 || st.Absent[0] != "/nonexistent/extra" || st.Optional["/nonexistent/extra"] != "Works without." {
		t.Errorf("absent %v, optional %v", st.Absent, st.Optional)
	}

	report := storageCall(t, e.sup, map[string]any{"read": path("model"), "write_at": path("model"), "content": "overwritten", "run": path("tool")})
	if report.Read != "content of model" || report.WriteAtError == "" {
		t.Errorf("declared file: %+v", report)
	}
	if report.RunError != "" || report.Run != "ran\n" {
		t.Errorf("declared command: %+v", report)
	}

	report = storageCall(t, e.sup, map[string]any{"read": path("secret"), "run": path("hidden-tool")})
	if report.ReadError == "" || report.RunError == "" {
		t.Errorf("undeclared paths were reachable: %+v", report)
	}

	// What the plugin stores is never something it runs.
	storageCall(t, e.sup, map[string]any{"write": "dropped", "content": "#!/bin/sh\necho ran\n"})
	if err := os.Chmod(filepath.Join(path("data"), "dropped"), 0o700); err != nil {
		t.Fatal(err)
	}
	if report := storageCall(t, e.sup, map[string]any{"run": filepath.Join(path("data"), "dropped")}); report.RunError == "" {
		t.Error("a file of the data directory was run")
	}
}

// An optional path that cannot be looked up is not one that is absent.
func TestMissingPaths(t *testing.T) {
	t.Parallel()

	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	absent, unreachable := file+"-absent", filepath.Join(file, "below")
	d := Descriptor{
		ReadOnly: []string{file, absent, unreachable},
		Optional: map[string]string{file: "a", absent: "b", unreachable: "c"},
	}
	missing, without := d.missingPaths()
	if !slices.Equal(missing, []string{unreachable}) || !slices.Equal(without, []string{absent}) {
		t.Errorf("missing %v, absent %v", missing, without)
	}
}

func TestUnwritableDataDirIsRefused(t *testing.T) {
	t.Parallel()

	requireIsolation(t)
	if os.Geteuid() == 0 {
		t.Skip("root writes everywhere")
	}

	data := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(data, 0o500); err != nil {
		t.Fatal(err)
	}

	e := start(t, Options{}, pluginSpec{id: "storage", binary: "storage", extra: fmt.Sprintf(`"data_dir": %q`, data)})
	if st := pluginStatus(t, e.sup, "storage"); st.State != StateRefused || !strings.Contains(st.Reason, "data directory") {
		t.Errorf("status = %s (%s), want refused", st.State, st.Reason)
	}
}

func TestLimitsOfABackgroundPlugin(t *testing.T) {
	t.Parallel()

	requireIsolation(t)

	e := start(t, Options{}, pluginSpec{id: "storage", binary: "storage", limits: `{"cpu_unlimited": true, "low_priority": true}`})
	if report := storageCall(t, e.sup, map[string]any{}); report.CPUSeconds != ^uint64(0) || report.Nice != 19 {
		t.Errorf("report = %+v, want no CPU limit and nice 19", report)
	}

	e = start(t, Options{}, pluginSpec{id: "storage", binary: "storage"})
	if report := storageCall(t, e.sup, map[string]any{}); report.CPUSeconds != DefaultCPUSeconds || report.Nice == 19 {
		t.Errorf("report = %+v, want the default limits", report)
	}
}

func TestResidentMemoryCap(t *testing.T) {
	t.Parallel()

	requireIsolation(t)

	e := start(t, Options{RestartBackoff: 10 * time.Millisecond},
		pluginSpec{id: "storage", binary: "storage", limits: `{"resident_bytes": 134217728}`})

	storageCall(t, e.sup, map[string]any{"hold_mib": 16})
	time.Sleep(2 * memoryInterval)
	if st := pluginStatus(t, e.sup, "storage"); st.State != StateReady {
		t.Fatalf("under the cap: %s (%s)", st.State, st.Reason)
	}

	// The call may end before the measure, or be cut by it.
	_, err := e.sup.Invoke(context.Background(), Call{Tool: "test.storage", Arguments: json.RawMessage(`{"hold_mib": 300}`)})
	if err != nil {
		if ce := callError(t, err, ErrCrashed); !strings.Contains(ce.Message, "memory limit") {
			t.Errorf("message = %q", ce.Message)
		}
	}

	deadline := time.Now().Add(10 * time.Second)
	for {
		st := pluginStatus(t, e.sup, "storage")
		if st.State == StateUnavailable {
			if !strings.Contains(st.Reason, "memory limit exceeded") || st.IncidentID == "" {
				t.Errorf("reason = %q, incident %q", st.Reason, st.IncidentID)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the plugin was not stopped")
		}
		time.Sleep(20 * time.Millisecond)
	}

	time.Sleep(20 * time.Millisecond)
	storageCall(t, e.sup, map[string]any{})
}

func TestStorageDescriptor(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	dir := filepath.Join(root, "plugins")
	for _, path := range []string{dir, filepath.Join(root, "bin")} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(dir, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}

	base := func() Descriptor {
		return Descriptor{ID: "p", Path: filepath.Join(root, "bin", "p"), SHA256: strings.Repeat("ab", 32)}
	}

	for name, test := range map[string]struct {
		change func(*Descriptor)
		want   string
	}{
		"plain":                         {func(d *Descriptor) { d.DataDir = filepath.Join(root, "data") }, ""},
		"descriptors":                   {func(d *Descriptor) { d.DataDir = dir }, "descriptors"},
		"parent of the descriptors":     {func(d *Descriptor) { d.DataDir = root }, "descriptors"},
		"link to the descriptors":       {func(d *Descriptor) { d.DataDir = filepath.Join(root, "link") }, "descriptors"},
		"binary":                        {func(d *Descriptor) { d.DataDir = filepath.Join(root, "bin") }, "binary"},
		"root":                          {func(d *Descriptor) { d.ReadOnly = []string{"/"} }, "root"},
		"read-only descriptors":         {func(d *Descriptor) { d.ReadOnly = []string{dir} }, "descriptors"},
		"relative read-only path":       {func(d *Descriptor) { d.ReadOnly = []string{"model"} }, "absolute"},
		"read-only path in the data":    {func(d *Descriptor) { d.DataDir = root + "/data"; d.ReadOnly = []string{root + "/data/m"} }, "data_dir"},
		"read-only path above the data": {func(d *Descriptor) { d.DataDir = root + "/bin/data"; d.ReadOnly = []string{root + "/bin"} }, "data_dir"},
		"optional path": {func(d *Descriptor) {
			d.ReadOnly, d.Optional = []string{"/opt/m"}, map[string]string{"/opt/m/": "By words."}
		}, ""},
		"optional path not given": {func(d *Descriptor) {
			d.ReadOnly, d.Optional = []string{"/opt/m"}, map[string]string{"/opt/n": "By words."}
		}, "not a path of read_only"},
		"optional path given twice": {func(d *Descriptor) {
			d.ReadOnly, d.Optional = []string{"/opt/m"}, map[string]string{"/opt/m": "By words.", "/opt/m/": "By hand."}
		}, "given twice"},
		"optional path unexplained": {func(d *Descriptor) { d.ReadOnly, d.Optional = []string{"/opt/m"}, map[string]string{"/opt/m": " "} }, "does not say"},
		"data in the libraries":     {func(d *Descriptor) { d.DataDir = "/usr/lib/lightness-plugin" }, "overlaps"},
		"two CPU limits":            {func(d *Descriptor) { d.Limits = Limits{CPUUnlimited: true, CPUSeconds: 5} }, "exclude"},
		"negative cap":              {func(d *Descriptor) { d.Limits.ResidentBytes = -1 }, "negative"},
	} {
		d := base()
		test.change(&d)
		err := d.validate(dir)
		if test.want == "" && err != nil || test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
			t.Errorf("%s: error = %v, want %q", name, err, test.want)
		}
	}

	// A data directory next to the descriptors is not one that holds them.
	d := base()
	d.DataDir = "data"
	if err := d.validate(dir); err != nil || d.DataDir != filepath.Join(dir, "data") {
		t.Errorf("relative data_dir: %s, %v", d.DataDir, err)
	}
}

func TestReadOnlyPathOverAnotherDataDirIsRefused(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	data := filepath.Join(root, "data")

	for name, readOnly := range map[string]string{"inside": filepath.Join(data, "models"), "above": root} {
		// The reader comes first: the order of the files does not matter.
		e := start(t, Options{},
			pluginSpec{id: "a-reader", binary: "counter", extra: fmt.Sprintf(`"read_only": [%q]`, readOnly)},
			pluginSpec{id: "b-storage", binary: "storage", extra: fmt.Sprintf(`"data_dir": %q`, data)},
		)

		if st := pluginStatus(t, e.sup, "a-reader"); st.State != StateRefused || !strings.Contains(st.Reason, "b-storage") {
			t.Errorf("%s: a-reader = %s (%s), want refused", name, st.State, st.Reason)
		}
		if st := pluginStatus(t, e.sup, "b-storage"); st.State != StateReady {
			t.Errorf("%s: b-storage = %s (%s)", name, st.State, st.Reason)
		}
	}
}

func TestDataDirOverTheTemporaryDirectoryIsRefused(t *testing.T) {
	t.Parallel()

	temp := shortTempDir(t)
	e := start(t, Options{TempDir: temp}, pluginSpec{id: "storage", binary: "storage", extra: fmt.Sprintf(`"data_dir": %q`, temp)})
	if st := pluginStatus(t, e.sup, "storage"); st.State != StateRefused || !strings.Contains(st.Reason, "temporary") {
		t.Errorf("status = %s (%s), want refused", st.State, st.Reason)
	}
}

func TestMemoryCapCoversTheStart(t *testing.T) {
	t.Parallel()

	requireIsolation(t)

	e := start(t, Options{}, pluginSpec{id: "storage", binary: "slowstart", limits: `{"resident_bytes": 67108864}`})
	if st := pluginStatus(t, e.sup, "storage"); st.State != StateUnavailable || !strings.Contains(st.Reason, "memory limit exceeded") {
		t.Errorf("status = %s (%s), want stopped for its memory", st.State, st.Reason)
	}
}

func TestMemoryThatCannotBeMeasuredStopsThePlugin(t *testing.T) {
	t.Parallel()

	requireIsolation(t)

	e := start(t, Options{}, pluginSpec{id: "storage", binary: "storage"})
	p := e.sup.procs[0]
	p.mu.Lock()
	client := p.client
	p.mu.Unlock()

	// No process has this number: every measure fails.
	var starting atomic.Pointer[string]
	done := make(chan struct{})
	run := &cmdRunner{cmd: &exec.Cmd{}, done: make(chan struct{})}
	go func() { e.sup.watchMemory(p, client, run, 1<<30, false, &starting); close(done) }()

	select {
	case <-done:
	case <-time.After((memoryAttempts + 5) * memoryInterval):
		t.Fatal("the plugin was not stopped")
	}
	if st := pluginStatus(t, e.sup, "storage"); st.State != StateUnavailable || !strings.Contains(st.Reason, "cannot be measured") {
		t.Errorf("status = %s (%s)", st.State, st.Reason)
	}
}

func TestVerifyStorageRefusesAWritableReadOnlyPath(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{dir, file} {
		if err := verifyStorage(launchSpec{Extra: []string{path}}); err == nil || !strings.Contains(err.Error(), "can be written") {
			t.Errorf("%s: error = %v", path, err)
		}
	}
	if data, _ := os.ReadFile(file); string(data) != "kept" {
		t.Errorf("the check changed the file: %q", data)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("the check left files: %v", entries)
	}
}

func TestSharedDataDirIsRefused(t *testing.T) {
	t.Parallel()

	data := filepath.Join(t.TempDir(), "data")
	e := start(t, Options{},
		pluginSpec{id: "a-storage", binary: "storage", extra: fmt.Sprintf(`"data_dir": %q`, data)},
		pluginSpec{id: "b-counter", binary: "counter", extra: fmt.Sprintf(`"data_dir": %q`, filepath.Join(data, "sub"))},
	)

	if st := pluginStatus(t, e.sup, "a-storage"); st.State != StateReady {
		t.Errorf("a-storage = %s (%s)", st.State, st.Reason)
	}
	if st := pluginStatus(t, e.sup, "b-counter"); st.State != StateRefused || !strings.Contains(st.Reason, "a-storage") {
		t.Errorf("b-counter = %s (%s), want refused", st.State, st.Reason)
	}
}
