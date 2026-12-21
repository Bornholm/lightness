package plugin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	sdksettings "github.com/bornholm/lightness/sdk/plugin/settings"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// binDir holds the plugin binaries, built once from the plugins module.
var binDir string

func TestMain(m *testing.M) {
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	dir, err := os.MkdirTemp("", "lightness-plugin-bin-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() { _ = os.RemoveAll(dir) }()

	cmd := exec.Command("go", "build", "-trimpath", "-o", dir+string(os.PathSeparator), "./render-pdf", "./web-search", "./examples/...")
	cmd.Dir = filepath.Join("..", "..", "plugins")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "build the plugins: %v\n%s", err, out)
		return 1
	}
	binDir = dir

	return m.Run()
}

// logBuffer collects the logs of a supervisor.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.buf.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.buf.String()
}

// records returns the decoded log records with the given message.
func (l *logBuffer) records(msg string) []map[string]any {
	var out []map[string]any
	for _, line := range strings.Split(l.String(), "\n") {
		var rec map[string]any
		if json.Unmarshal([]byte(line), &rec) == nil && rec["msg"] == msg {
			out = append(out, rec)
		}
	}

	return out
}

var (
	isolationOnce sync.Once
	isolationErr  error
)

// isolationAvailable tells whether this environment can apply the controls.
func isolationAvailable(t *testing.T) error {
	isolationOnce.Do(func() {
		iso, err := resolveIsolation("")
		if err == nil {
			err = iso.probe(context.Background(), t.TempDir())
		}
		isolationErr = err
	})

	return isolationErr
}

type pluginSpec struct {
	id, binary string
	sha256     string
	user       string
	limits     string
	// extra holds more fields of the descriptor, as JSON members.
	extra string
}

type env struct {
	sup     *Supervisor
	logs    *logBuffer
	tempDir string
}

func checksum(t *testing.T, path string) string {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)

	return hex.EncodeToString(sum[:])
}

// start writes the descriptors and starts a supervisor. Isolation is applied
// when the environment allows it; otherwise the insecure development mode
// lets the tests that are not about isolation run.
func start(t *testing.T, opts Options, specs ...pluginSpec) *env {
	t.Helper()

	dir := t.TempDir()
	for _, s := range specs {
		path := filepath.Join(binDir, s.binary)
		sum := s.sha256
		if sum == "" {
			sum = checksum(t, path)
		}
		limits := s.limits
		if limits == "" {
			limits = "{}"
		}
		user := ""
		if s.user != "" {
			user = fmt.Sprintf(`"user": %q,`, s.user)
		}
		extra := s.extra
		if extra != "" {
			extra += ","
		}
		desc := fmt.Sprintf(`{"id": %q, "path": %q, "sha256": %q, "version": "test", %s %s "limits": %s}`, s.id, path, sum, user, extra, limits)
		if err := os.WriteFile(filepath.Join(dir, s.id+".json"), []byte(desc), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	logs := &logBuffer{}
	opts.Dir = dir
	opts.Logger = slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	if opts.TempDir == "" {
		opts.TempDir = shortTempDir(t)
	}
	if isolationAvailable(t) != nil {
		opts.InsecureDev = true
	}

	sup := New(opts)
	t.Cleanup(func() { _ = sup.Close() })

	if err := sup.Start(context.Background()); err != nil {
		t.Fatal(err)
	}

	return &env{sup: sup, logs: logs, tempDir: opts.TempDir}
}

// shortTempDir returns a temporary directory with a short path: t.TempDir
// holds the name of the test, and the Unix socket of a plugin, two levels
// below the work directory, must fit in 107 bytes.
func shortTempDir(t *testing.T) string {
	t.Helper()

	dir, err := os.MkdirTemp("", "lt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	return dir
}

func pluginStatus(t *testing.T, sup *Supervisor, id string) Status {
	t.Helper()

	for _, st := range sup.Plugins() {
		if st.ID == id {
			return st
		}
	}
	t.Fatalf("no plugin %s", id)

	return Status{}
}

func callError(t *testing.T, err error, kind error) *CallError {
	t.Helper()

	if !errors.Is(err, kind) {
		t.Fatalf("error = %v, want %v", err, kind)
	}

	var ce *CallError
	if !errors.As(err, &ce) {
		t.Fatalf("error %T is not a *CallError", err)
	}

	return ce
}

func TestChecksumMismatchIsRefused(t *testing.T) {
	e := start(t, Options{}, pluginSpec{id: "counter", binary: "counter", sha256: strings.Repeat("ab", 32)})

	st := pluginStatus(t, e.sup, "counter")
	if st.State != StateRefused || !strings.Contains(st.Reason, "checksum") {
		t.Fatalf("status = %s (%s), want refused for the checksum", st.State, st.Reason)
	}
	if len(e.sup.Tools()) != 0 {
		t.Errorf("tools = %v, want none", e.sup.Tools())
	}
	if len(e.logs.records("plugin ready")) != 0 {
		t.Error("the plugin was launched")
	}

	_, err := e.sup.Invoke(context.Background(), Call{Tool: "test.count"})
	_ = callError(t, err, ErrUnknownTool)
}

func TestIncompatibleContractIsRefused(t *testing.T) {
	e := start(t, Options{},
		pluginSpec{id: "incompatible", binary: "incompatible"},
		pluginSpec{id: "counter", binary: "counter"},
	)

	st := pluginStatus(t, e.sup, "incompatible")
	if st.State != StateRefused || !strings.Contains(st.Reason, "contract") {
		t.Fatalf("status = %s (%s), want refused for the contract", st.State, st.Reason)
	}

	for _, tool := range e.sup.Tools() {
		if tool.Plugin == "incompatible" {
			t.Errorf("tool %s of a refused plugin is listed", tool.Name)
		}
	}
	if st := pluginStatus(t, e.sup, "counter"); st.State != StateReady {
		t.Errorf("counter = %s (%s), want ready", st.State, st.Reason)
	}
}

func TestInvalidDescriptorIsRefused(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "broken.yaml"), []byte("id: broken\npath: x\nsha256: nope\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	sup := New(Options{Dir: dir, TempDir: shortTempDir(t)})
	t.Cleanup(func() { _ = sup.Close() })
	if err := sup.Start(context.Background()); err != nil {
		t.Fatal(err)
	}

	st := pluginStatus(t, sup, "broken")
	if st.State != StateRefused || !strings.Contains(st.Reason, "sha256") {
		t.Fatalf("status = %s (%s), want refused", st.State, st.Reason)
	}
}

func TestRenderPDF(t *testing.T) {
	e := start(t, Options{}, pluginSpec{id: "render-pdf", binary: "render-pdf"})

	if st := pluginStatus(t, e.sup, "render-pdf"); st.State != StateReady {
		t.Fatalf("render-pdf = %s (%s)", st.State, st.Reason)
	}

	tools := e.sup.Tools()
	if len(tools) != 1 || tools[0].Name != "documents.render_pdf" || tools[0].External() {
		t.Fatalf("tools = %+v", tools)
	}

	args := `{"markdown": "# Compte rendu\n\nLes élèves ont **réussi** l'exercice.\n\n- un\n- deux\n", "title": "Séance du jour"}`
	res, err := e.sup.Invoke(context.Background(), Call{Tool: "documents.render_pdf", Arguments: json.RawMessage(args), CorrelationID: "pdf-1"})
	if err != nil {
		t.Fatal(err)
	}

	if len(res.Files) != 1 {
		t.Fatalf("files = %d, want 1", len(res.Files))
	}
	pdf := res.Files[0]
	if pdf.MediaType != "application/pdf" || pdf.Name != "Séance-du-jour.pdf" {
		t.Errorf("file = %s (%s)", pdf.Name, pdf.MediaType)
	}
	if !bytes.HasPrefix(pdf.Content, []byte("%PDF-")) {
		t.Fatalf("content starts with %q", pdf.Content[:min(8, len(pdf.Content))])
	}
	if len(pdf.Content) < 2000 || !bytes.Contains(pdf.Content, []byte("/Type /Page")) || !bytes.Contains(pdf.Content, []byte("%%EOF")) {
		t.Errorf("the PDF holds no page (%d bytes)", len(pdf.Content))
	}

	var meta struct {
		File  string `json:"file"`
		Pages int    `json:"pages"`
		Bytes int    `json:"bytes"`
	}
	if err := json.Unmarshal(res.JSON, &meta); err != nil || meta.Pages != 1 || meta.Bytes != len(pdf.Content) {
		t.Errorf("content = %s (%v)", res.JSON, err)
	}
}

func TestPluginReceivesOnlyTheCall(t *testing.T) {
	const secret = "host-secret-value-6f1e"
	t.Setenv("LIGHTNESS_TEST_SECRET", secret)

	e := start(t, Options{}, pluginSpec{id: "echo", binary: "echo"})

	const marker = "argument-marker-93a2"
	args := `{"text":"` + marker + `","n":3}`
	attachment := File{Name: "notes.txt", MediaType: "text/plain", Content: []byte("attachment " + marker)}

	res, err := e.sup.Invoke(context.Background(), Call{
		Tool:          "test.echo",
		Arguments:     json.RawMessage(args),
		Attachments:   []File{attachment},
		CorrelationID: "corr-42",
	})
	if err != nil {
		t.Fatal(err)
	}

	var got struct {
		Tool        string          `json:"tool"`
		Arguments   json.RawMessage `json:"arguments"`
		Attachments []struct {
			Name      string `json:"name"`
			MediaType string `json:"media_type"`
			Size      int    `json:"size"`
			SHA256    string `json:"sha256"`
		} `json:"attachments"`
		CorrelationID string   `json:"correlation_id"`
		Args          []string `json:"args"`
		Environment   []string `json:"environment"`
		WorkDir       string   `json:"workdir"`
	}
	if err := json.Unmarshal(res.JSON, &got); err != nil {
		t.Fatal(err)
	}

	if got.Tool != "test.echo" || string(got.Arguments) != args || got.CorrelationID != "corr-42" {
		t.Errorf("call = %s %s %s", got.Tool, got.Arguments, got.CorrelationID)
	}
	sum := sha256.Sum256(attachment.Content)
	if len(got.Attachments) != 1 || got.Attachments[0].Name != "notes.txt" || got.Attachments[0].MediaType != "text/plain" ||
		got.Attachments[0].SHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("attachments = %+v", got.Attachments)
	}
	if len(got.Args) != 1 {
		t.Errorf("process arguments = %q, want only its name", got.Args)
	}

	// The environment holds the go-plugin handshake and the temporary
	// directory, nothing of the server.
	allowed := map[string]bool{
		"LIGHTNESS_PLUGIN_MAGIC_COOKIE": true, "PLUGIN_MIN_PORT": true, "PLUGIN_MAX_PORT": true,
		"PLUGIN_PROTOCOL_VERSIONS": true, "PLUGIN_UNIX_SOCKET_DIR": true, "TMPDIR": true,
	}
	for _, kv := range got.Environment {
		name, _, _ := strings.Cut(kv, "=")
		if !allowed[name] {
			t.Errorf("environment variable %s reached the plugin", name)
		}
		if strings.Contains(kv, secret) {
			t.Errorf("the secret of the server reached the plugin")
		}
	}

	if !strings.HasPrefix(got.WorkDir, e.tempDir) {
		t.Errorf("work directory %s is not under %s", got.WorkDir, e.tempDir)
	}

	// Neither the arguments nor the attachments are logged.
	if logs := e.logs.String(); strings.Contains(logs, marker) {
		t.Errorf("the logs hold the content of the call:\n%s", logs)
	}

	// The work directory is ephemeral.
	_ = e.sup.Close()
	if _, err := os.Stat(got.WorkDir); !os.IsNotExist(err) {
		t.Errorf("work directory %s survives the plugin (%v)", got.WorkDir, err)
	}
}

func TestInvalidArgumentsNeverReachThePlugin(t *testing.T) {
	e := start(t, Options{}, pluginSpec{id: "counter", binary: "counter"})
	ctx := context.Background()

	for _, args := range []string{`{"label": 42}`, `{"unknown": true}`, `[]`, `{"label": "x"} trailing`, `not json`} {
		_, err := e.sup.Invoke(ctx, Call{Tool: "test.count", Arguments: json.RawMessage(args)})
		if !errors.Is(err, ErrInvalidArguments) {
			t.Fatalf("arguments %s: error = %v, want invalid arguments (%+v)", args, err, e.sup.Plugins())
		}
	}

	_, err := e.sup.Invoke(ctx, Call{Tool: "test.unknown"})
	_ = callError(t, err, ErrUnknownTool)

	res, err := e.sup.Invoke(ctx, Call{Tool: "test.count", Arguments: json.RawMessage(`{"label":"ok"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if string(res.JSON) != `{"count":1}` {
		t.Errorf("count = %s, want 1: a refused call reached the plugin", res.JSON)
	}
}

func TestInputSizeBudget(t *testing.T) {
	e := start(t, Options{}, pluginSpec{id: "echo", binary: "echo"})

	big := File{Name: "big.bin", MediaType: "application/octet-stream", Content: make([]byte, 2<<20)}
	_, err := e.sup.Invoke(context.Background(), Call{Tool: "test.echo", Attachments: []File{big}})
	_ = callError(t, err, ErrBudgetExceeded)
}

func TestCrashIsAnIncident(t *testing.T) {
	e := start(t, Options{RestartBackoff: 200 * time.Millisecond},
		pluginSpec{id: "crash", binary: "crash"},
		pluginSpec{id: "counter", binary: "counter"},
	)
	ctx := context.Background()

	_, err := e.sup.Invoke(ctx, Call{Tool: "test.crash", CorrelationID: "crash-1"})
	ce := callError(t, err, ErrCrashed)
	if ce.IncidentID == "" {
		t.Error("no incident identifier")
	}
	if !ce.ExternalEffect || !ce.ExternalStateUnknown() {
		t.Error("the crash of a tool with an external effect must leave its state unknown")
	}

	st := pluginStatus(t, e.sup, "crash")
	if st.State != StateUnavailable || st.IncidentID != ce.IncidentID {
		t.Errorf("crash = %s, incident %q, want unavailable with %q", st.State, st.IncidentID, ce.IncidentID)
	}

	// The incident is logged with its identifier.
	if recs := e.logs.records("plugin crashed during a call"); len(recs) != 1 || recs[0]["incident_id"] != ce.IncidentID {
		t.Errorf("incident logs = %v", recs)
	}

	// Another plugin still answers.
	if _, err := e.sup.Invoke(ctx, Call{Tool: "test.count"}); err != nil {
		t.Fatalf("counter after the crash: %v", err)
	}

	// During the backoff the plugin stays unavailable.
	_, err = e.sup.Invoke(ctx, Call{Tool: "test.crash", CorrelationID: "crash-2"})
	_ = callError(t, err, ErrUnavailable)

	// After it, the process starts again for a new call, which is a new
	// incident; the failed call was never sent again.
	time.Sleep(300 * time.Millisecond)
	_, err = e.sup.Invoke(ctx, Call{Tool: "test.crash", CorrelationID: "crash-3"})
	again := callError(t, err, ErrCrashed)
	if again.IncidentID == ce.IncidentID {
		t.Error("the second crash has the incident of the first")
	}

	sent := map[string]int{}
	for _, rec := range e.logs.records("plugin call started") {
		if id, _ := rec["correlation_id"].(string); id != "" {
			sent[id]++
		}
	}
	if sent["crash-1"] != 1 || sent["crash-2"] != 0 || sent["crash-3"] != 1 {
		t.Errorf("calls sent to the plugin = %v, want crash-1 and crash-3 once each", sent)
	}
	if n := len(e.logs.records("plugin restarting")); n != 1 {
		t.Errorf("restarts = %d, want 1", n)
	}
}

func TestCancelReturnsAtOnce(t *testing.T) {
	e := start(t, Options{}, pluginSpec{id: "slow", binary: "slow"})

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)

	started := time.Now()
	res, err := e.sup.Invoke(ctx, Call{Tool: "test.slow_send", Arguments: json.RawMessage(`{"ms": 800}`), CorrelationID: "slow-1"})
	elapsed := time.Since(started)

	if res != nil {
		t.Errorf("result = %+v, want none", res)
	}
	ce := callError(t, err, ErrCanceled)
	if !ce.ExternalStateUnknown() {
		t.Error("a canceled call of a transmitting tool must leave its state unknown")
	}
	if elapsed > 500*time.Millisecond {
		t.Errorf("Invoke returned after %v, want at once after the cancellation", elapsed)
	}

	// The plugin finishes its work later; its answer goes nowhere and the
	// plugin keeps serving.
	time.Sleep(800 * time.Millisecond)
	if st := pluginStatus(t, e.sup, "slow"); st.State != StateReady {
		t.Errorf("slow = %s (%s)", st.State, st.Reason)
	}
	res, err = e.sup.Invoke(context.Background(), Call{Tool: "test.slow_send", Arguments: json.RawMessage(`{"ms": 0}`), CorrelationID: "slow-2"})
	if err != nil || res.Text != "sent" {
		t.Fatalf("next call = %+v, %v", res, err)
	}

	for _, rec := range e.logs.records("plugin call done") {
		if rec["correlation_id"] == "slow-1" {
			t.Error("the canceled call was recorded as done")
		}
	}
}

func TestTimeBudget(t *testing.T) {
	e := start(t, Options{}, pluginSpec{id: "slow", binary: "slow"})

	started := time.Now()
	_, err := e.sup.Invoke(context.Background(), Call{Tool: "test.slow_send", Arguments: json.RawMessage(`{"ms": 3000}`)})
	elapsed := time.Since(started)

	ce := callError(t, err, ErrBudgetExceeded)
	if !ce.ExternalStateUnknown() {
		t.Error("a timeout of a transmitting tool must leave its state unknown")
	}
	if elapsed < 900*time.Millisecond || elapsed > 2*time.Second {
		t.Errorf("Invoke returned after %v, want about the budget of 1s", elapsed)
	}
}

func TestConcurrencyLimit(t *testing.T) {
	e := start(t, Options{}, pluginSpec{id: "slow", binary: "slow", limits: `{"concurrency": 1}`})

	var wg sync.WaitGroup
	started := time.Now()
	errs := make(chan error, 2)
	for range 2 {
		wg.Go(func() {
			_, err := e.sup.Invoke(context.Background(), Call{Tool: "test.slow_send", Arguments: json.RawMessage(`{"ms": 300}`)})
			errs <- err
		})
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if elapsed := time.Since(started); elapsed < 600*time.Millisecond {
		t.Errorf("two calls took %v with a concurrency of 1, want them one after the other", elapsed)
	}
}

func TestIsolation(t *testing.T) {
	if err := isolationAvailable(t); err != nil {
		t.Skipf("this environment cannot apply the isolation controls: %v", err)
	}

	hostFile := filepath.Join(t.TempDir(), "host-secret.txt")
	if err := os.WriteFile(hostFile, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	e := start(t, Options{}, pluginSpec{id: "escape", binary: "escape"})

	st := pluginStatus(t, e.sup, "escape")
	if st.State != StateReady || st.Insecure {
		t.Fatalf("escape = %s (%s), insecure %v", st.State, st.Reason, st.Insecure)
	}

	// A Unix socket of the host: a network namespace does not hide those.
	socketPath := filepath.Join(shortTempDir(t), "host.sock")
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()

	args, _ := json.Marshal(map[string]string{"address": "1.1.1.1:53", "path": hostFile, "socket": socketPath})
	res, err := e.sup.Invoke(context.Background(), Call{Tool: "test.escape", Arguments: args})
	if err != nil {
		t.Fatal(err)
	}

	var got struct {
		NetworkError string   `json:"network_error"`
		UDPError     string   `json:"udp_error"`
		UnixError    string   `json:"unix_error"`
		Interfaces   []string `json:"interfaces"`
		FileError    string   `json:"file_error"`
		FileBytes    int      `json:"file_bytes"`
	}
	if err := json.Unmarshal(res.JSON, &got); err != nil {
		t.Fatal(err)
	}

	// Three layers refuse the network: the seccomp filter denies connect,
	// Landlock denies TCP, and the network namespace has nothing but a
	// loopback interface, which the plugin still uses to serve go-plugin
	// through its Unix socket.
	if got.NetworkError == "" || got.UDPError == "" {
		t.Error("the plugin opened an outgoing connection")
	}
	for _, iface := range got.Interfaces {
		if !strings.HasPrefix(iface, "lo ") {
			t.Errorf("the plugin sees the interface %s", iface)
		}
	}
	t.Logf("tcp: %s; udp: %s; interfaces: %v", got.NetworkError, got.UDPError, got.Interfaces)

	// A network namespace does not hide the Unix sockets of the host; the
	// seccomp filter does.
	if got.UnixError == "" {
		t.Error("the plugin connected to a Unix socket of the host")
	}
	t.Logf("unix socket: %s", got.UnixError)

	if landlockABI() > 0 {
		if got.FileError == "" {
			t.Error("the plugin read a file of the host despite Landlock")
		}
		t.Logf("file: %s", got.FileError)
	} else {
		t.Logf("no Landlock in this kernel: the file read gave %q, %d bytes", got.FileError, got.FileBytes)
	}
}

func TestDedicatedAccountWithoutRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("runs as root")
	}

	spec := pluginSpec{id: "counter", binary: "counter", user: "65534:65534"}

	dir := t.TempDir()
	path := filepath.Join(binDir, spec.binary)
	desc := fmt.Sprintf(`{"id": "counter", "path": %q, "sha256": %q, "user": "65534:65534"}`, path, checksum(t, path))
	if err := os.WriteFile(filepath.Join(dir, "counter.json"), []byte(desc), 0o600); err != nil {
		t.Fatal(err)
	}

	// Without the insecure mode the plugin is refused.
	sup := New(Options{Dir: dir, TempDir: shortTempDir(t)})
	t.Cleanup(func() { _ = sup.Close() })
	if err := sup.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	st := pluginStatus(t, sup, "counter")
	if st.State != StateRefused || !strings.Contains(st.Reason, "root") {
		t.Fatalf("status = %s (%s), want refused", st.State, st.Reason)
	}

	// In insecure development mode it runs, and says so.
	dev := New(Options{Dir: dir, TempDir: shortTempDir(t), InsecureDev: true})
	t.Cleanup(func() { _ = dev.Close() })
	if err := dev.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	st = pluginStatus(t, dev, "counter")
	if st.State != StateReady || !st.Insecure {
		t.Fatalf("status = %s (%s), insecure %v, want ready and insecure", st.State, st.Reason, st.Insecure)
	}
}

// A tool built outside of the server with the SDK alone works through the
// same path as the reference tool (AC-12).
func TestSecondTool(t *testing.T) {
	e := start(t, Options{},
		pluginSpec{id: "render-pdf", binary: "render-pdf"},
		pluginSpec{id: "wordcount", binary: "wordcount"},
	)

	var names []string
	for _, tool := range e.sup.Tools() {
		names = append(names, tool.Name)
		if tool.Name == "text.word_count" && (tool.Command == nil || tool.Command.Name != "wordcount" || tool.Command.Argument != "text" || tool.Command.Prompt) {
			t.Errorf("the command of text.word_count: %+v", tool.Command)
		}
	}
	if strings.Join(names, ",") != "documents.render_pdf,text.stats_for_agent,text.word_count" {
		t.Fatalf("tools = %v", names)
	}

	res, err := e.sup.Invoke(context.Background(), Call{Tool: "text.word_count", Arguments: json.RawMessage(`{"text": "Bonjour à tous\nles élèves"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if string(res.JSON) != `{"characters":25,"lines":2,"words":5}` {
		t.Errorf("result = %s", res.JSON)
	}
}

// A plugin declares a family of settings: the supervisor knows it, and a call
// carries the settings and the turn to the plugin.
func TestSettings(t *testing.T) {
	e := start(t, Options{}, pluginSpec{id: "settings", binary: "settings"}, pluginSpec{id: "render-pdf", binary: "render-pdf"})

	st := pluginStatus(t, e.sup, "settings")
	if st.State != StateReady {
		t.Fatalf("settings = %s (%s)", st.State, st.Reason)
	}

	if st.Settings == nil || st.Settings.Label != "Réglages d'essai" || len(st.Settings.Fields) != 6 {
		t.Fatalf("settings = %+v", st.Settings)
	}

	// A plugin that declares none has none.
	if other := pluginStatus(t, e.sup, "render-pdf"); other.Settings != nil {
		t.Errorf("render-pdf has settings: %+v", other.Settings)
	}

	res, err := e.sup.Invoke(context.Background(), Call{
		Tool: "test.settings", Arguments: json.RawMessage(`{}`), CorrelationID: "s-1",
		Settings: json.RawMessage(`{"max_bytes":42}`), TurnID: "tour-1",
	})
	if err != nil {
		t.Fatal(err)
	}

	var got struct {
		Settings map[string]any `json:"settings"`
		Turn     string         `json:"turn"`
	}
	if err := json.Unmarshal(res.JSON, &got); err != nil {
		t.Fatal(err)
	}

	if got.Turn != "tour-1" || got.Settings["max_bytes"] != float64(42) {
		t.Errorf("the plugin received %s", res.JSON)
	}
}

// A family that does not hold makes the server refuse the plugin.
func TestInvalidSettingsAreRefused(t *testing.T) {
	cases := map[string]string{
		"not json":      `{`,
		"unknown field": `{"label":"x","fields":[{"name":"a","label":"A","type":"boolean","default":true}],"extra":1}`,
		"no field":      `{"label":"x","fields":[]}`,
		"bad default":   `{"label":"x","fields":[{"name":"a","label":"A","type":"integer","default":"un"}]}`,
	}

	for name, raw := range cases {
		if _, err := checkSettings([]byte(raw)); err == nil {
			t.Errorf("%s: the family was accepted", name)
		}
	}

	if settings, err := checkSettings(nil); err != nil || settings != nil {
		t.Errorf("no family: %v %v", settings, err)
	}
}

// A plugin with network access reaches the network of the server, on the
// ports its descriptor lists, and dials through the guard of the SDK, which
// refuses internal addresses but the hosts the descriptor admits. The other
// families of sockets stay closed.
func TestNetworkAccess(t *testing.T) {
	listen := func() (net.Listener, string) {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = l.Close() })

		go func() {
			for {
				conn, err := l.Accept()
				if err != nil {
					return
				}
				_ = conn.Close()
			}
		}()

		return l, l.Addr().String()
	}

	_, allowed := listen()
	_, other := listen()
	_, port, _ := net.SplitHostPort(allowed)

	hostFile := filepath.Join(t.TempDir(), "host-secret.txt")
	if err := os.WriteFile(hostFile, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	e := start(t, Options{}, pluginSpec{
		id: "netprobe", binary: "netprobe",
		extra: fmt.Sprintf(`"network": {"ports": [%s], "allowed_hosts": ["localhost"]}, "settings": {"searxng_url": "http://searxng:8080", "engines": ["a", "b"]}`, port),
	})

	st := pluginStatus(t, e.sup, "netprobe")
	if st.State != StateReady {
		t.Fatalf("netprobe = %s (%s)", st.State, st.Reason)
	}
	if st.Network == nil || len(st.Network.Ports) != 1 || st.Network.AllowedHosts[0] != "localhost" {
		t.Fatalf("network = %+v", st.Network)
	}

	socketPath := filepath.Join(shortTempDir(t), "host.sock")
	unixListener, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unixListener.Close() }()

	args, _ := json.Marshal(map[string]any{
		"allowed": allowed, "other": other, "socket": socketPath, "host_file": hostFile,
		"guarded": []string{allowed, "localhost:" + port, "169.254.169.254:80"},
	})
	res, err := e.sup.Invoke(context.Background(), Call{Tool: "test.netprobe", Arguments: args})
	if err != nil {
		t.Fatal(err)
	}

	var got struct {
		AllowedError  string            `json:"allowed_error"`
		OtherError    string            `json:"other_error"`
		Guarded       map[string]string `json:"guarded"`
		AllowedHosts  []string          `json:"allowed_hosts"`
		Deployment    map[string]any    `json:"deployment"`
		DatagramError string            `json:"datagram_error"`
		UDPError      string            `json:"udp_error"`
		MPTCPError    string            `json:"mptcp_error"`
		SCTPError     string            `json:"sctp_error"`
		TCPError      string            `json:"tcp_error"`
		NetlinkError  string            `json:"netlink_error"`
		UnixError     string            `json:"unix_error"`
		ResolvError   string            `json:"resolv_error"`
		FileError     string            `json:"file_error"`
	}
	if err := json.Unmarshal(res.JSON, &got); err != nil {
		t.Fatal(err)
	}
	t.Logf("netprobe: %s", res.JSON)

	if got.AllowedError != "" {
		t.Errorf("the plugin could not reach its port: %s", got.AllowedError)
	}

	// The guard of the SDK refuses an internal address, but the host the
	// operator admitted.
	if !strings.Contains(got.Guarded[allowed], "not reachable from lightness") {
		t.Errorf("the guard let %s through: %q", allowed, got.Guarded[allowed])
	}
	if got.Guarded["localhost:"+port] != "" {
		t.Errorf("the guard refused the admitted host: %s", got.Guarded["localhost:"+port])
	}
	if got.Guarded["169.254.169.254:80"] == "" {
		t.Error("the guard let the metadata service through")
	}

	if len(got.AllowedHosts) != 1 || got.Deployment["searxng_url"] != "http://searxng:8080" {
		t.Errorf("the plugin received hosts %v and deployment %v", got.AllowedHosts, got.Deployment)
	}

	if err := isolationAvailable(t); err != nil {
		t.Logf("no isolation here, the rest is not checked: %v", err)

		return
	}

	if st.Insecure {
		t.Fatal("the plugin runs without isolation")
	}

	if !strings.Contains(got.MPTCPError, "not permitted") || !strings.Contains(got.SCTPError, "not permitted") || got.TCPError != "" {
		t.Errorf("the protocols are not checked: mptcp %q, sctp %q, tcp %q", got.MPTCPError, got.SCTPError, got.TCPError)
	}
	if got.DatagramError == "" || got.NetlinkError == "" || got.UDPError == "" {
		t.Errorf("the plugin created a socket it must not: datagram %q, netlink %q, udp %q", got.DatagramError, got.NetlinkError, got.UDPError)
	}

	if got.ResolvError != "" {
		t.Errorf("the plugin cannot read the configuration of the resolver: %s", got.ResolvError)
	}

	if landlockABI() > 0 && got.FileError == "" {
		t.Error("the plugin read a file of the host despite Landlock")
	}

	if landlockABI() >= 4 && got.OtherError == "" {
		t.Error("the plugin reached a TCP port its descriptor does not list")
	}

	t.Logf("Landlock ABI %d; other port: %q; Unix socket of the host: %q", landlockABI(), got.OtherError, got.UnixError)
}

// A descriptor with a bad network block is refused.
func TestNetworkDescriptor(t *testing.T) {
	for name, network := range map[string]string{
		"port zero":    `{"ports": [0]}`,
		"port too big": `{"ports": [70000]}`,
		"url as host":  `{"allowed_hosts": ["http://searxng"]}`,
		"host:port":    `{"allowed_hosts": ["searxng:8080"]}`,
	} {
		d := Descriptor{ID: "x", Path: "/bin/true", SHA256: strings.Repeat("a", 64)}
		if err := json.Unmarshal([]byte(network), &d.Network); err != nil {
			t.Fatal(err)
		}

		if err := d.validate("/"); err == nil {
			t.Errorf("%s: the descriptor was accepted", name)
		}
	}

	d := Descriptor{ID: "x", Path: "/bin/true", SHA256: strings.Repeat("a", 64), Network: &Network{AllowedHosts: []string{"searxng", "10.0.0.2", "[fd00::1]"}}}
	if err := d.validate("/"); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(d.Network.Ports) != "[80 443]" || d.Network.AllowedHosts[2] != "fd00::1" {
		t.Errorf("network = %+v", d.Network)
	}
}

// The web-search plugin searches through the SearXNG instance its
// descriptor names, an internal host the operator admits, with the settings
// of the caller, and counts the searches of a turn.
func TestWebSearchPlugin(t *testing.T) {
	searx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("format") != "json" {
			http.NotFound(w, r)

			return
		}

		_, _ = fmt.Fprintf(w, `{"results": [{"url": "https://a.gouv.fr/x", "title": "A", "content": "safesearch=%s"}, {"url": "https://b.exemple.com/y", "title": "B"}]}`, r.URL.Query().Get("safesearch"))
	}))
	defer searx.Close()

	_, port, _ := net.SplitHostPort(strings.TrimPrefix(searx.URL, "http://"))

	e := start(t, Options{}, pluginSpec{
		id: "web-search", binary: "web-search",
		extra: fmt.Sprintf(`"network": {"ports": [443, %s], "allowed_hosts": ["127.0.0.1"]}, "settings": {"searxng_url": %q}`, port, searx.URL),
	})

	st := pluginStatus(t, e.sup, "web-search")
	if st.State != StateReady || st.Settings == nil || st.Settings.Label != "Recherche sur Internet" {
		t.Fatalf("web-search = %s (%s), settings %+v", st.State, st.Reason, st.Settings)
	}

	values, _, err := sdksettings.Effective(*st.Settings, map[string]json.RawMessage{
		"domains": json.RawMessage(`{"allow": ["*.gouv.fr"]}`), "max_searches_per_turn": json.RawMessage(`1`),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	search := func() (*Result, error) {
		return e.sup.Invoke(context.Background(), Call{
			Tool: "web.search", Arguments: json.RawMessage(`{"query": "démarches"}`), Settings: values, TurnID: "turn-1",
		})
	}

	res, err := search()
	if err != nil {
		t.Fatal(err)
	}

	var got struct {
		Results []struct {
			URL     string `json:"url"`
			Snippet string `json:"snippet"`
		} `json:"results"`
		Hidden int `json:"hidden"`
	}
	if err := json.Unmarshal(res.JSON, &got); err != nil {
		t.Fatal(err)
	}

	if len(got.Results) != 1 || got.Results[0].URL != "https://a.gouv.fr/x" || got.Results[0].Snippet != "safesearch=1" || got.Hidden != 1 {
		t.Errorf("the plugin answered %s", res.JSON)
	}

	if _, err := search(); err == nil || !strings.Contains(err.Error(), "already made 1 searches") {
		t.Errorf("a second search of the turn: %v", err)
	}
}
