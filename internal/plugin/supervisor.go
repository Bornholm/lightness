// Package plugin supervises the server plugins: it loads the descriptors the
// operator deployed, checks each binary against its pinned SHA-256 and its
// contract version, launches it isolated, and runs bounded calls to its
// tools.
//
// The package knows nothing of users, roles or conversations. Deciding
// whether a call is allowed is the caller's job, done before Invoke; Invoke
// only guarantees that what reaches a plugin is a validated call within the
// budgets the tool declared, and that what comes back matches the tool's
// declaration.
package plugin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"mime"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	sdk "github.com/bornholm/lightness/sdk/plugin"
	"github.com/bornholm/lightness/sdk/plugin/pluginv1"
	"github.com/google/uuid"
	"github.com/hashicorp/go-hclog"
	goplugin "github.com/hashicorp/go-plugin"
	"github.com/hashicorp/go-plugin/runner"
	"github.com/pkg/errors"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// State is the state of a plugin.
type State string

const (
	// StateReady means the plugin runs and its tools can be called.
	StateReady State = "ready"
	// StateUnavailable means the plugin is not running: it crashed or failed
	// to start. The supervisor starts it again on a later call.
	StateUnavailable State = "unavailable"
	// StateRefused means the plugin is never launched as it is: wrong
	// checksum, incompatible contract, invalid declaration or isolation that
	// cannot be applied. Its tools do not exist.
	StateRefused State = "refused"
)

// Effect is what a tool may do besides computing its answer.
type Effect string

const (
	EffectRead           Effect = Effect(sdk.EffectRead)
	EffectTransmit       Effect = Effect(sdk.EffectTransmit)
	EffectModifyExternal Effect = Effect(sdk.EffectModifyExternal)
)

// External tells whether the effect reaches outside of the server.
func (e Effect) External() bool {
	return e == EffectTransmit || e == EffectModifyExternal
}

// Tool is a tool as its plugin declared it in Describe.
type Tool struct {
	Plugin         string
	Name           string
	Description    string
	Input          map[string]any
	Output         map[string]any
	TimeoutMs      int
	MaxInputBytes  int64
	MaxOutputBytes int64
	Effects        []Effect
	// Command makes the tool a command of the conversation too.
	Command *sdk.Command
	// ObjectType is the type of the objects the tool requires, empty for none.
	ObjectType string
}

// External tells whether the tool declares an effect outside of the server.
func (t Tool) External() bool {
	for _, e := range t.Effects {
		if e.External() {
			return true
		}
	}

	return false
}

// Status is the state of one plugin, for the administration.
type Status struct {
	Descriptor
	State  State
	Reason string
	// IncidentID is the last incident of the plugin, if any.
	IncidentID string
	// Insecure tells that the plugin runs without the isolation controls,
	// in insecure development mode.
	Insecure bool
	Tools    []Tool
	// Missing are the read-only paths of the descriptor that did not exist
	// at the last launch, the optional ones left out.
	Missing []string
	// Absent are the optional ones that did not exist. Descriptor.Optional
	// says what each changes.
	Absent []string
	// Settings is the family of settings the plugin adds to the policies,
	// nil when it declares none. It stays known while the plugin is
	// unavailable, from its last description.
	Settings *sdk.Settings
	// Job is the background job of the plugin, nil when it declares none.
	Job *JobInfo
	// Objects are the types of objects of the plugin.
	Objects []sdk.ObjectType
}

// File is a file attached to a call or produced by it.
type File struct {
	Name      string
	MediaType string
	Content   []byte
}

// Call is one call of a tool.
type Call struct {
	Tool string
	// Arguments is the JSON object of the arguments. Empty means {}.
	Arguments     json.RawMessage
	Attachments   []File
	CorrelationID string
	// Objects are the ones the caller may use, of the type the tool requires.
	Objects []Object
	// Settings are the effective settings of the caller, a JSON object, for
	// a plugin that declares a family. Empty otherwise.
	Settings json.RawMessage
	// TurnID identifies the turn of the agent the call belongs to. Empty
	// outside a turn.
	TurnID string
}

// Result is the answer of a call: Text or JSON for the model, and the files
// the tool produced.
type Result struct {
	Text  string
	JSON  json.RawMessage
	Files []File
}

// Options configures a Supervisor.
type Options struct {
	// Dir holds one descriptor per plugin. Empty means no plugin.
	Dir string
	// InsecureDev launches plugins even when the isolation controls cannot
	// be applied. Their status says so.
	InsecureDev bool
	Logger      *slog.Logger
	// TempDir is where the ephemeral work directories are created. Empty
	// means the system default.
	TempDir string
	// StartTimeout bounds the start and the Describe of a plugin. Zero means
	// 10 seconds.
	StartTimeout time.Duration
	// RestartBackoff is the least time between a failure of a plugin and its
	// next start. Zero means 2 seconds.
	RestartBackoff time.Duration
	// MaxTimeout and MaxBytes cap the budgets a tool may declare. A tool
	// declaring more is refused with its plugin. Zero means 10 minutes and
	// 64 MiB.
	MaxTimeout time.Duration
	MaxBytes   int64
	// JobSilence is how long a job may go without a sign of life. Past it
	// the plugin is stopped. Zero means 10 minutes.
	JobSilence time.Duration
	// JobStop is how long a canceled run may take to end before the next one
	// takes the plugin down, and how long the end of a run waits for a
	// storage that does not let go. Zero means 10 seconds.
	JobStop time.Duration
}

func (o Options) withDefaults() Options {
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.StartTimeout <= 0 {
		o.StartTimeout = 10 * time.Second
	}
	if o.RestartBackoff <= 0 {
		o.RestartBackoff = 2 * time.Second
	}
	if o.MaxTimeout <= 0 {
		o.MaxTimeout = 10 * time.Minute
	}
	if o.MaxBytes <= 0 {
		o.MaxBytes = 64 << 20
	}
	if o.JobSilence <= 0 {
		o.JobSilence = 10 * time.Minute
	}
	if o.JobStop <= 0 {
		o.JobStop = 10 * time.Second
	}

	return o
}

// maxSocketPath is the longest path of a Unix socket on Linux.
const maxSocketPath = 107

// grpcOverhead is the room left in a gRPC message beyond the budgets.
const grpcOverhead = 64 << 10

// Supervisor runs the plugins. It is safe for concurrent use.
type Supervisor struct {
	opts Options
	log  *slog.Logger

	mu        sync.RWMutex
	procs     []*proc
	toolOwner map[string]*proc
	closed    bool

	isoMu    sync.Mutex
	isoCache map[string]isoResult
}

type isoResult struct {
	iso isolation
	err error
}

// proc is one plugin and its process.
type proc struct {
	desc    Descriptor
	loadErr error
	sem     chan struct{}

	// jobMu is held by the run of the job in progress, previewMu by the
	// preview.
	jobMu, previewMu sync.Mutex
	// stuck are the locations the job does without for now.
	stuck stuckLocations

	// launchMu serializes the starts of the process.
	launchMu sync.Mutex

	mu       sync.Mutex
	state    State
	reason   string
	incident string
	insecure bool
	tools    map[string]*toolEntry
	order    []string
	settings *sdk.Settings
	job      *JobInfo
	objects  []sdk.ObjectType
	client   *goplugin.Client
	rpc      pluginv1.PluginClient
	workDir  string
	missing  []string
	absent   []string
	// death is the last recorded end of a process.
	death    death
	failedAt time.Time
}

// death is the end of one process. It outlives the next launch, so that a
// call the process took down reports why, however fast the plugin restarts.
type death struct {
	client           *goplugin.Client
	incident, reason string
}

type toolEntry struct {
	Tool
	input  *jsonschema.Schema
	output *jsonschema.Schema
}

// New returns a supervisor. Nothing is loaded before Start.
func New(opts Options) *Supervisor {
	opts = opts.withDefaults()

	return &Supervisor{
		opts:      opts,
		log:       opts.Logger.With("component", "plugins"),
		toolOwner: map[string]*proc{},
		isoCache:  map[string]isoResult{},
	}
}

// Start loads the descriptors, then checks, launches and describes every
// plugin. A plugin that fails is recorded with its state; only an unreadable
// directory is an error.
func (s *Supervisor) Start(ctx context.Context) error {
	if s.opts.Dir == "" {
		return nil
	}

	descriptors, err := loadDescriptors(s.opts.Dir)
	if err != nil {
		return err
	}

	procs := make([]*proc, 0, len(descriptors))
	for _, d := range descriptors {
		p := &proc{desc: d.Descriptor, loadErr: d.err, state: StateUnavailable}
		if d.err != nil {
			p.state, p.reason = StateRefused, d.err.Error()
			s.log.Warn("plugin refused", "plugin", d.ID, "reason", p.reason)
		} else {
			p.sem = make(chan struct{}, d.Limits.Concurrency)
		}
		procs = append(procs, p)
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return errors.New("supervisor closed")
	}
	s.procs = procs
	s.mu.Unlock()

	for _, p := range procs {
		if p.loadErr != nil {
			continue
		}

		p.launchMu.Lock()
		s.launch(ctx, p)
		p.launchMu.Unlock()
	}

	return nil
}

// Plugins returns the status of every plugin, in ID order.
func (s *Supervisor) Plugins() []Status {
	s.mu.RLock()
	procs := s.procs
	s.mu.RUnlock()

	out := make([]Status, 0, len(procs))
	for _, p := range procs {
		p.mu.Lock()
		st := Status{
			Descriptor: p.desc,
			State:      p.state,
			Reason:     p.reason,
			IncidentID: p.incident,
			Insecure:   p.insecure,
			Settings:   p.settings,
			Missing:    append([]string(nil), p.missing...),
			Absent:     append([]string(nil), p.absent...),
			Job:        p.job,
			Objects:    p.objects,
		}
		for _, name := range p.order {
			st.Tools = append(st.Tools, p.tools[name].Tool)
		}
		p.mu.Unlock()

		st.Destinations = append([]string(nil), st.Destinations...)
		out = append(out, st)
	}

	return out
}

// Tools returns the tools of the ready plugins, in name order.
func (s *Supervisor) Tools() []Tool {
	var out []Tool
	for _, st := range s.Plugins() {
		if st.State == StateReady {
			out = append(out, st.Tools...)
		}
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })

	return out
}

// Close stops every plugin. Calls in flight end as crashed or canceled.
func (s *Supervisor) Close() error {
	s.mu.Lock()
	s.closed = true
	procs := s.procs
	s.mu.Unlock()

	for _, p := range procs {
		p.mu.Lock()
		client, workDir := p.client, p.workDir
		p.client, p.rpc, p.workDir = nil, nil, ""
		if p.state == StateReady {
			p.state, p.reason = StateUnavailable, "supervisor closed"
		}
		p.mu.Unlock()

		stopProcess(client, workDir)
	}

	return nil
}

func stopProcess(client *goplugin.Client, workDir string) {
	if client != nil {
		client.Kill()
	}
	if workDir != "" {
		_ = os.RemoveAll(workDir)
	}
}

// isolationFor resolves and probes, once per account, the isolation of the
// plugins that run as that account.
func (s *Supervisor) isolationFor(ctx context.Context, account string) (isolation, error) {
	s.isoMu.Lock()
	defer s.isoMu.Unlock()

	if r, ok := s.isoCache[account]; ok {
		return r.iso, r.err
	}

	iso, err := resolveIsolation(account)
	if err == nil {
		err = iso.probe(ctx, s.opts.TempDir)
	}
	if err != nil {
		s.log.Warn("plugin isolation cannot be applied", "account", account, "reason", err.Error())
	} else {
		s.log.Info("plugin isolation verified", "account", account)
	}

	s.isoCache[account] = isoResult{iso: iso, err: err}

	return iso, err
}

// launch starts the process of p and describes its tools. The caller holds
// p.launchMu. The outcome is recorded in p.
func (s *Supervisor) launch(ctx context.Context, p *proc) {
	log := s.log.With("plugin", p.desc.ID)

	missing, absent := p.desc.missingPaths()
	if len(missing) > 0 {
		log.Warn("plugin read-only paths missing", "paths", strings.Join(missing, ", "))
	}
	if len(absent) > 0 {
		log.Info("plugin optional paths absent", "paths", strings.Join(absent, ", "))
	}
	p.mu.Lock()
	p.missing, p.absent = missing, absent
	p.mu.Unlock()

	refuse := func(reason string) {
		p.mu.Lock()
		p.state, p.reason = StateRefused, reason
		p.mu.Unlock()
		s.releaseTools(p, nil)
		log.Warn("plugin refused", "reason", reason)
	}
	unavailable := func(reason string) {
		p.mu.Lock()
		p.state, p.reason, p.failedAt = StateUnavailable, reason, time.Now()
		p.mu.Unlock()
		log.Warn("plugin unavailable", "reason", reason)
	}

	iso, isoErr := s.isolationFor(ctx, p.desc.User)
	insecure := false
	if isoErr != nil {
		if !s.opts.InsecureDev {
			refuse("isolation cannot be applied: " + isoErr.Error())
			return
		}
		iso, insecure = iso.degraded(), true
		log.Warn("plugin launched without isolation (insecure development mode)", "reason", isoErr.Error())
	}

	binary, err := openBinary(p.desc)
	if err != nil {
		refuse(err.Error())
		return
	}
	binaryOpen := true
	closeBinary := func() {
		if binaryOpen {
			binary.Close()
			binaryOpen = false
		}
	}
	defer closeBinary()

	// The name is short: the Unix socket of the plugin lives two levels
	// below, and a socket path is limited to 107 bytes.
	workDir, err := os.MkdirTemp(s.opts.TempDir, "lp")
	if err != nil {
		unavailable("create the work directory: " + err.Error())
		return
	}
	if len(workDir)+len("/plugin-dir0000000000/plugin0000000000") > maxSocketPath {
		_ = os.RemoveAll(workDir)
		refuse("the temporary directory " + filepath.Dir(workDir) + " is too deep for the Unix socket of the plugin")
		return
	}
	if err := iso.chown(workDir); err != nil {
		_ = os.RemoveAll(workDir)
		refuse("give the work directory to the plugin account: " + err.Error())
		return
	}

	if p.desc.DataDir != "" {
		err := prepareDataDir(p.desc.DataDir, iso)
		if err == nil && within(resolvePath(workDir), resolvePath(p.desc.DataDir)) {
			err = errors.New("data_dir: the directory holds the temporary directory of the server")
		}
		if err != nil {
			_ = os.RemoveAll(workDir)
			refuse(err.Error())
			return
		}
	}

	report, reportW, err := os.Pipe()
	if err != nil {
		_ = os.RemoveAll(workDir)
		unavailable("create a pipe: " + err.Error())
		return
	}
	defer report.Close()
	reportOpen := true
	closeReport := func() {
		if reportOpen {
			reportW.Close()
			reportOpen = false
		}
	}
	defer closeReport()

	limits := p.desc.Limits
	spec := launchSpec{
		CPUSeconds:   uint64(limits.CPUSeconds),
		MemoryBytes:  uint64(limits.MemoryBytes),
		MaxProcesses: uint64(limits.MaxProcesses),
		MaxOpenFiles: uint64(limits.MaxOpenFiles),
		WorkDir:      workDir,
		BinaryPath:   p.desc.Path,
		DataDir:      p.desc.DataDir,
		Extra:        p.desc.ReadOnly,
		LowPriority:  limits.LowPriority,
	}
	if limits.CPUUnlimited {
		spec.CPUSeconds = 0
	}
	if network := p.desc.Network; network != nil {
		spec.Network = true
		// The dialer of the SDK resolves names over TCP, on port 53.
		spec.Ports = append(spec.Ports, 53)
		for _, port := range network.Ports {
			if port != 53 {
				spec.Ports = append(spec.Ports, uint16(port))
			}
		}

		if !iso.boundsPorts() {
			log.Warn("plugin network ports not bounded", "reason", "the kernel has no Landlock network rules (ABI 4, Linux 6.7): the plugin may connect to any TCP port")
		}
	}
	if !iso.boundsProcesses() {
		spec.MaxProcesses = 0
	}

	// stopped is why the watch of the memory ended a plugin that starts.
	var stopped atomic.Pointer[string]

	var client *goplugin.Client
	client = goplugin.NewClient(&goplugin.ClientConfig{
		HandshakeConfig:  sdk.Handshake,
		Plugins:          sdk.PluginSet(nil),
		AllowedProtocols: []goplugin.Protocol{goplugin.ProtocolGRPC},
		// The plugin gets the handshake variables and nothing of the
		// environment of the server.
		SkipHostEnv:      true,
		UnixSocketConfig: &goplugin.UnixSocketConfig{TempDir: workDir},
		StartTimeout:     s.opts.StartTimeout,
		// The output of a plugin is never logged: it may hold what the
		// plugin received.
		Logger: hclog.NewNullLogger(),
		RunnerFunc: func(_ hclog.Logger, cmd *exec.Cmd, socketDir string) (runner.Runner, error) {
			if err := iso.chown(socketDir); err != nil {
				return nil, err
			}

			env := append(cmd.Env, "TMPDIR="+workDir)
			if p.desc.DataDir != "" {
				env = append(env, sdk.DataDirKey+"="+p.desc.DataDir)
			}

			c, err := iso.launcherCmd(spec, env, reportW, binary)
			if err != nil {
				return nil, err
			}

			var run *cmdRunner
			run, err = newCmdRunner(p.desc.ID, c, func() {
				closeReport()
				closeBinary()
				if limits.ResidentBytes > 0 && c.Process != nil {
					go s.watchMemory(p, client, run, c.Process.Pid, insecure, &stopped)
				}
			})

			return run, err
		},
	})

	fail := func(err error, refused bool) {
		client.Kill()
		_ = os.RemoveAll(workDir)
		closeReport()

		reason := err.Error()
		if msg := readReport(report); msg != "" {
			// The launcher could not apply a control.
			reason, refused = "isolation: "+msg, true
		}
		if strings.Contains(strings.ToLower(err.Error()), "incompatible api version") {
			reason, refused = "incompatible contract version: "+err.Error(), true
		}

		if why := stopped.Load(); why != nil {
			reason, refused = *why, false
		}

		if refused {
			refuse(reason)
		} else {
			unavailable(reason)
		}
	}

	rpcClient, err := client.Client()
	if err != nil {
		fail(errors.Wrap(err, "start"), false)
		return
	}

	raw, err := rpcClient.Dispense(sdk.PluginName)
	if err != nil {
		fail(errors.Wrap(err, "dispense"), false)
		return
	}

	pc, ok := raw.(pluginv1.PluginClient)
	if !ok {
		fail(errors.New("unexpected client type"), true)
		return
	}

	describeCtx, cancel := context.WithTimeout(ctx, s.opts.StartTimeout)
	res, err := pc.Describe(describeCtx, &pluginv1.DescribeRequest{})
	cancel()
	if err != nil {
		fail(errors.Wrap(err, "describe"), false)
		return
	}

	if v := res.GetContractVersion(); v != sdk.ContractVersion {
		fail(errors.Errorf("incompatible contract version: the plugin speaks %d, the server %d", v, sdk.ContractVersion), true)
		return
	}

	tools, order, err := s.checkTools(p.desc.ID, res.GetTools())
	if err != nil {
		fail(err, true)
		return
	}

	settings, err := checkSettings(res.GetSettings())
	if err != nil {
		fail(err, true)
		return
	}

	job, err := checkJob(res.GetJob())
	if err != nil {
		fail(err, true)
		return
	}

	objects, err := checkObjects(res.GetObjects(), tools)
	if err != nil {
		fail(err, true)
		return
	}

	if conflict := s.claimTools(p, order); conflict != "" {
		fail(errors.Errorf("tool %s is already declared by the plugin %s", conflict, s.ownerOf(conflict)), true)
		return
	}

	p.mu.Lock()
	p.state, p.reason, p.insecure = StateReady, "", insecure
	p.tools, p.order, p.settings, p.job, p.objects = tools, order, settings, job, objects
	p.client, p.rpc, p.workDir = client, pc, workDir
	p.mu.Unlock()

	log.Info("plugin ready", "tools", strings.Join(order, ","), "insecure", insecure)
}

// checkSettings decodes and checks the family of settings a plugin
// declares. Empty means the plugin has none, as a plugin of an earlier SDK.
func checkSettings(raw []byte) (*sdk.Settings, error) {
	if len(raw) == 0 {
		return nil, nil
	}

	// An unknown key may carry a constraint, a bound for one, that this
	// server would drop without a word: a plugin built on a later SDK is
	// refused rather than half understood.
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()

	var settings sdk.Settings
	if err := decoder.Decode(&settings); err != nil {
		return nil, errors.Wrap(err, "invalid settings")
	}

	if err := sdk.CheckSettings(settings); err != nil {
		return nil, errors.WithStack(err)
	}

	return &settings, nil
}

// checkObjects decodes and checks the types of objects a plugin declares, and
// that its tools name no other.
func checkObjects(raw []byte, tools map[string]*toolEntry) ([]sdk.ObjectType, error) {
	var types []sdk.ObjectType
	if len(raw) > 0 {
		// As for the settings, an unknown key is not dropped.
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&types); err != nil {
			return nil, errors.Wrap(err, "invalid types of objects")
		}
		if err := sdk.CheckObjectTypes(types); err != nil {
			return nil, errors.WithStack(err)
		}
	}

	known := map[string]bool{"": true}
	for _, t := range types {
		known[t.ID] = true
	}
	for name, tool := range tools {
		if !known[tool.ObjectType] {
			return nil, errors.Errorf("tool %s: unknown type of object %q", name, tool.ObjectType)
		}
	}

	return types, nil
}

func readReport(r *os.File) string {
	_ = r.SetReadDeadline(time.Now().Add(time.Second))

	data, _ := io.ReadAll(io.LimitReader(r, 4<<10))

	var report probeReport
	if err := json.Unmarshal(data, &report); err != nil {
		return ""
	}

	return report.Error
}

// openBinary opens the binary of the plugin and checks its checksum on the
// open file, through go-plugin's SecureConfig, so that the bytes checked are
// the bytes launched.
func openBinary(d Descriptor) (*os.File, error) {
	f, err := os.Open(d.Path)
	if err != nil {
		return nil, errors.Wrap(err, "open the binary")
	}

	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		f.Close()
		return nil, errors.New("the binary is not a regular file")
	}
	if info.Mode().Perm()&0o002 != 0 {
		f.Close()
		return nil, errors.New("the binary is writable by any user")
	}

	sum, _ := hex.DecodeString(d.SHA256)
	secure := &goplugin.SecureConfig{Checksum: sum, Hash: sha256.New()}

	ok, err := secure.Check(binaryPath(f))
	if err != nil {
		f.Close()
		return nil, errors.Wrap(err, "checksum the binary")
	}
	if !ok {
		f.Close()
		return nil, errors.New("the checksum of the binary does not match the descriptor")
	}

	return f, nil
}

// checkTools validates what Describe returned.
func (s *Supervisor) checkTools(pluginID string, declared []*pluginv1.Tool) (map[string]*toolEntry, []string, error) {
	if len(declared) == 0 {
		return nil, nil, errors.New("the plugin declares no tool")
	}

	tools := make(map[string]*toolEntry, len(declared))
	order := make([]string, 0, len(declared))

	for _, t := range declared {
		name := t.GetName()
		if !sdk.ValidName(name) {
			return nil, nil, errors.Errorf("tool %q: not a qualified identifier", name)
		}
		if _, dup := tools[name]; dup {
			return nil, nil, errors.Errorf("tool %s: declared twice", name)
		}

		timeout := time.Duration(t.GetTimeoutMs()) * time.Millisecond
		if timeout <= 0 || timeout > s.opts.MaxTimeout {
			return nil, nil, errors.Errorf("tool %s: time budget %v out of (0, %v]", name, timeout, s.opts.MaxTimeout)
		}
		maxIn, maxOut := int64(t.GetMaxInputBytes()), int64(t.GetMaxOutputBytes())
		if maxIn <= 0 || maxIn > s.opts.MaxBytes || maxOut <= 0 || maxOut > s.opts.MaxBytes {
			return nil, nil, errors.Errorf("tool %s: size budgets out of (0, %d]", name, s.opts.MaxBytes)
		}

		effects := make([]Effect, 0, len(t.GetEffects()))
		for _, e := range t.GetEffects() {
			effect, ok := sdk.EffectFromProto(e)
			if !ok {
				return nil, nil, errors.Errorf("tool %s: unknown effect %v", name, e)
			}
			effects = append(effects, Effect(effect))
		}

		input, inputMap, err := compileSchema(name+".input", t.GetInputSchema())
		if err != nil {
			return nil, nil, errors.Wrapf(err, "tool %s: input schema", name)
		}

		entry := &toolEntry{
			Tool: Tool{
				Plugin:         pluginID,
				Name:           name,
				Description:    t.GetDescription(),
				Input:          inputMap,
				TimeoutMs:      int(timeout.Milliseconds()),
				MaxInputBytes:  maxIn,
				MaxOutputBytes: maxOut,
				Effects:        effects,
				ObjectType:     t.GetObjectType(),
			},
			input: input,
		}

		if declared := t.GetCommand(); declared != nil {
			command := sdk.Command{
				Name: declared.GetName(), Description: declared.GetDescription(), Hint: declared.GetHint(),
				Argument: declared.GetArgument(), Prompt: declared.GetPrompt(),
			}
			if err := sdk.CheckCommand(command, inputMap); err != nil {
				return nil, nil, errors.Wrapf(err, "tool %s", name)
			}

			entry.Command = &command
		}

		if len(t.GetOutputSchema()) > 0 {
			if entry.output, entry.Output, err = compileSchema(name+".output", t.GetOutputSchema()); err != nil {
				return nil, nil, errors.Wrapf(err, "tool %s: output schema", name)
			}
		}

		tools[name] = entry
		order = append(order, name)
	}

	sort.Strings(order)

	return tools, order, nil
}

// claimTools records p as the owner of its tools, and returns the first tool
// another plugin already owns.
func (s *Supervisor) claimTools(p *proc, names []string) string {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, name := range names {
		if owner, ok := s.toolOwner[name]; ok && owner != p {
			return name
		}
	}

	for name, owner := range s.toolOwner {
		if owner == p {
			delete(s.toolOwner, name)
		}
	}
	for _, name := range names {
		s.toolOwner[name] = p
	}

	return ""
}

// releaseTools forgets the tools of p, except those in keep.
func (s *Supervisor) releaseTools(p *proc, keep []string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	kept := map[string]bool{}
	for _, name := range keep {
		kept[name] = true
	}

	for name, owner := range s.toolOwner {
		if owner == p && !kept[name] {
			delete(s.toolOwner, name)
		}
	}
}

func (s *Supervisor) ownerOf(tool string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if p, ok := s.toolOwner[tool]; ok {
		return p.desc.ID
	}

	return ""
}

// Invoke runs one call. Every error is a *CallError.
func (s *Supervisor) Invoke(ctx context.Context, call Call) (*Result, error) {
	s.mu.RLock()
	p := s.toolOwner[call.Tool]
	closed := s.closed
	s.mu.RUnlock()

	if p == nil || closed {
		return nil, &CallError{Kind: ErrUnknownTool, Tool: call.Tool}
	}

	log := s.log.With("plugin", p.desc.ID, "tool", call.Tool, "correlation_id", call.CorrelationID)

	entry, pc, client, err := s.ready(ctx, p, call.Tool)
	if err != nil {
		log.Info("plugin call refused", "kind", errorKind(err))
		return nil, err
	}

	fail := func(kind error, msg string) *CallError {
		return &CallError{Kind: kind, Plugin: p.desc.ID, Tool: call.Tool, Message: msg, ExternalEffect: entry.External()}
	}

	args := []byte(call.Arguments)
	if len(strings.TrimSpace(string(args))) == 0 {
		args = []byte("{}")
	}

	size := int64(len(args))
	for _, f := range call.Attachments {
		size += int64(len(f.Content))
	}
	if size > entry.MaxInputBytes {
		log.Info("plugin call refused", "kind", "input_budget")
		return nil, fail(ErrBudgetExceeded, "the arguments and attachments exceed the size budget of the tool")
	}

	// The settings travel besides the arguments, in a budget of their own.
	contextBytes := len(call.Settings) + len(p.desc.deployment)
	if p.desc.Network != nil {
		for _, host := range p.desc.Network.AllowedHosts {
			contextBytes += len(host) + 8
		}
	}
	if contextBytes > sdk.MaxContextBytes {
		log.Warn("plugin call refused", "kind", "settings_too_large", "bytes", contextBytes)
		return nil, fail(ErrRefused, "the settings of this tool are too large to send to its plugin: an administrator must reduce them")
	}

	// A tool that works on objects never runs without one: it could take
	// nothing for everything.
	objects, objectBytes := objectsToProto(call.Objects)
	switch {
	case entry.ObjectType != "" && len(objects) == 0:
		log.Info("plugin call refused", "kind", "no_object")
		return nil, fail(ErrRefused, "there is nothing this tool may work on")
	case objectBytes > sdk.MaxObjectsBytes:
		log.Warn("plugin call refused", "kind", "objects_too_large", "bytes", objectBytes)
		return nil, fail(ErrRefused, "the objects of this tool are too large to send to its plugin: an administrator must reduce them")
	}
	for _, object := range objects {
		if object.GetType() != entry.ObjectType {
			return nil, fail(ErrRefused, "an object of another type was given to this tool")
		}
	}

	if err := validateJSON(entry.input, args); err != nil {
		log.Info("plugin call refused", "kind", "invalid_arguments")
		return nil, fail(ErrInvalidArguments, err.Error())
	}

	req := &pluginv1.InvokeRequest{
		Tool: call.Tool, Arguments: args, CorrelationId: call.CorrelationID,
		Settings: call.Settings, TurnId: call.TurnID, Deployment: p.desc.deployment, Objects: objects,
	}
	if p.desc.Network != nil {
		req.NetworkAllowedHosts = p.desc.Network.AllowedHosts
	}
	for _, f := range call.Attachments {
		req.Attachments = append(req.Attachments, &pluginv1.File{Name: f.Name, MediaType: f.MediaType, Content: f.Content})
	}

	// The time budget runs from here, and covers the wait for a free slot.
	callCtx, cancel := context.WithTimeoutCause(ctx, time.Duration(entry.TimeoutMs)*time.Millisecond, errTimeout)
	defer cancel()

	select {
	case p.sem <- struct{}{}:
	case <-callCtx.Done():
		return nil, s.interrupted(timedOut(callCtx), fail, false, log)
	}

	type answer struct {
		res *pluginv1.InvokeResponse
		err error
	}
	answers := make(chan answer, 1)
	started := time.Now()

	log.Debug("plugin call started")

	go func() {
		defer func() { <-p.sem }()

		res, err := pc.Invoke(callCtx, req,
			grpc.MaxCallSendMsgSize(int(entry.MaxInputBytes)+grpcOverhead+contextBytes+objectBytes),
			grpc.MaxCallRecvMsgSize(int(entry.MaxOutputBytes)+grpcOverhead),
		)
		answers <- answer{res: res, err: err}
	}()

	var ans answer
	select {
	case <-callCtx.Done():
		// The answer, if one ever comes, stays in the buffered channel and
		// is collected with it.
		return nil, s.interrupted(timedOut(callCtx), fail, true, log)
	case ans = <-answers:
	}

	// An answer racing a cancellation is late: it is thrown away.
	if callCtx.Err() != nil {
		return nil, s.interrupted(timedOut(callCtx), fail, true, log)
	}

	duration := time.Since(started)

	if ans.err != nil {
		switch code := status.Code(ans.err); code {
		case codes.DeadlineExceeded, codes.Canceled:
			// The deadline reached gRPC before the timer of the context
			// fired: the call ended on its budget or on the caller.
			if ctx.Err() != nil {
				return nil, s.interrupted(false, fail, true, log)
			}
			if code == codes.DeadlineExceeded || timedOut(callCtx) {
				return nil, s.interrupted(true, fail, true, log)
			}
		case codes.ResourceExhausted:
			log.Info("plugin call failed", "kind", "output_budget", "duration", duration)
			return nil, fail(ErrBudgetExceeded, "the answer exceeds the size budget of the tool")
		case codes.NotFound:
			log.Warn("plugin call failed", "kind", "undeclared_tool", "duration", duration)
			return nil, fail(ErrInvalidOutput, "the plugin does not know the tool it declared")
		}

		incident, reason := s.crashed(p, client, reasonCrashed, ans.err, false)
		message := "the plugin stopped during the call"
		if reason != reasonCrashed {
			message += ": " + reason
		}
		e := fail(ErrCrashed, message)
		e.IncidentID, e.unanswered = incident, true
		log.Error("plugin crashed during a call", "incident_id", incident, "duration", duration, "external_effect", e.ExternalEffect)

		return nil, e
	}

	result, err := checkResult(entry, ans.res)
	if err != nil {
		var ce *CallError
		if errors.As(err, &ce) {
			ce.Plugin, ce.Tool, ce.ExternalEffect = p.desc.ID, call.Tool, entry.External()
		}
		log.Info("plugin call failed", "kind", errorKind(err), "duration", duration)

		return nil, err
	}

	log.Debug("plugin call done", "duration", duration, "files", len(result.Files))

	return result, nil
}

var errTimeout = errors.New("time budget exceeded")

// timedOut tells whether the context of a call ended on the time budget of
// the tool rather than on the caller.
func timedOut(callCtx context.Context) bool {
	return errors.Is(context.Cause(callCtx), errTimeout)
}

// interrupted builds the error of a call that ended on its context: a
// timeout of the tool's budget or a cancellation by the caller.
func (s *Supervisor) interrupted(timeout bool, fail func(error, string) *CallError, reached bool, log *slog.Logger) error {
	var e *CallError
	if timeout {
		e = fail(ErrBudgetExceeded, errTimeout.Error())
	} else {
		e = fail(ErrCanceled, "")
	}
	e.unanswered = reached

	log.Info("plugin call interrupted", "kind", errorKind(e), "reached_plugin", reached, "external_effect", e.ExternalEffect)

	return e
}

// ready returns the tool and a running process, starting the plugin again
// if it crashed and its backoff elapsed. Without a tool name, for the job, the
// tool is nil.
func (s *Supervisor) ready(ctx context.Context, p *proc, tool string) (*toolEntry, pluginv1.PluginClient, *goplugin.Client, error) {
	unavailable := func(reason string) error {
		return &CallError{Kind: ErrUnavailable, Plugin: p.desc.ID, Tool: tool, Message: reason}
	}

	for attempt := 0; ; attempt++ {
		p.mu.Lock()
		if p.state == StateReady && p.client != nil && p.client.Exited() {
			// The process died while no call was running.
			client := p.client
			p.mu.Unlock()
			_, _ = s.crashed(p, client, reasonCrashed, errors.New("exited while idle"), true)
			p.mu.Lock()
		}

		state, failedAt := p.state, p.failedAt
		if state == StateReady {
			entry, ok := p.tools[tool]
			pc, client := p.rpc, p.client
			p.mu.Unlock()
			if !ok && tool != "" {
				return nil, nil, nil, &CallError{Kind: ErrUnknownTool, Plugin: p.desc.ID, Tool: tool}
			}

			return entry, pc, client, nil
		}
		reason := p.reason
		p.mu.Unlock()

		if state == StateRefused && tool == "" {
			return nil, nil, nil, unavailable(reason)
		}
		if state == StateRefused {
			return nil, nil, nil, &CallError{Kind: ErrUnknownTool, Plugin: p.desc.ID, Tool: tool, Message: reason}
		}
		if attempt > 0 || time.Since(failedAt) < s.opts.RestartBackoff {
			return nil, nil, nil, unavailable(reason)
		}

		p.launchMu.Lock()
		p.mu.Lock()
		again := p.state != StateReady && p.failedAt.Equal(failedAt)
		p.mu.Unlock()
		if again {
			s.log.Info("plugin restarting", "plugin", p.desc.ID)
			s.launch(ctx, p)
		}
		p.launchMu.Unlock()
	}
}

// reasonCrashed is the reason of a plugin whose process died on its own.
const reasonCrashed = "crashed"

// crashed records the death of the process of p, once per process, and
// returns the incident identifier and the recorded reason. A process that died while idle may start
// again at once; one that died during a call waits for the backoff.
func (s *Supervisor) crashed(p *proc, client *goplugin.Client, reason string, cause error, idle bool) (string, string) {
	p.mu.Lock()
	if p.client != client || client == nil {
		// Another call already recorded this death.
		incident, recorded := p.incident, reasonCrashed
		if p.death.client == client && client != nil {
			incident, recorded = p.death.incident, p.death.reason
		}
		p.mu.Unlock()

		return incident, recorded
	}

	incident := uuid.NewString()
	workDir := p.workDir
	p.state, p.reason, p.incident, p.failedAt = StateUnavailable, reason, incident, time.Now()
	p.death = death{client: client, incident: incident, reason: reason}
	if idle {
		p.failedAt = time.Time{}
	}
	p.client, p.rpc, p.workDir = nil, nil, ""
	p.mu.Unlock()

	// The error of gRPC says how the connection broke; it holds nothing of
	// the call.
	s.log.Error("plugin unavailable", "plugin", p.desc.ID, "incident_id", incident, "cause", status.Code(cause).String())

	go stopProcess(client, workDir)

	return incident, reason
}

// checkResult checks an answer against the declaration of the tool.
func checkResult(entry *toolEntry, res *pluginv1.InvokeResponse) (*Result, error) {
	if msg := res.GetError(); msg != "" {
		if len(msg) > 4096 {
			msg = msg[:4096]
		}

		return nil, &CallError{Kind: ErrToolFailed, Message: msg}
	}

	result := &Result{Text: res.GetText()}
	if res.GetContent() != nil {
		if js, ok := res.GetContent().(*pluginv1.InvokeResponse_Json); ok {
			result.JSON = json.RawMessage(js.Json)
		}
	}

	size := int64(len(result.Text) + len(result.JSON))
	for _, f := range res.GetFiles() {
		size += int64(len(f.GetContent()))
	}
	if size > entry.MaxOutputBytes {
		return nil, &CallError{Kind: ErrBudgetExceeded, Message: "the answer exceeds the size budget of the tool"}
	}

	switch {
	case entry.output != nil:
		if result.JSON == nil {
			return nil, &CallError{Kind: ErrInvalidOutput, Message: "the tool declares an output schema but answered text"}
		}
		if err := validateJSON(entry.output, result.JSON); err != nil {
			return nil, &CallError{Kind: ErrInvalidOutput, Message: err.Error()}
		}
	case result.JSON != nil:
		if !json.Valid(result.JSON) {
			return nil, &CallError{Kind: ErrInvalidOutput, Message: "the JSON content is not valid"}
		}
	}

	for _, f := range res.GetFiles() {
		if err := checkFile(f); err != nil {
			return nil, &CallError{Kind: ErrInvalidOutput, Message: err.Error()}
		}
		result.Files = append(result.Files, File{Name: f.GetName(), MediaType: f.GetMediaType(), Content: f.GetContent()})
	}

	return result, nil
}

// checkFile checks the name and the media type of a produced file. The name
// is a bare name: where the file goes is the caller's decision.
func checkFile(f *pluginv1.File) error {
	name := f.GetName()
	if name == "" || name == "." || name == ".." || len(name) > 255 || strings.ContainsAny(name, "/\\\x00") {
		return errors.Errorf("invalid file name %q", name)
	}

	if _, _, err := mime.ParseMediaType(f.GetMediaType()); err != nil {
		return errors.Errorf("file %q: invalid media type", name)
	}

	return nil
}

func errorKind(err error) string {
	var ce *CallError
	if errors.As(err, &ce) {
		return ce.Kind.Error()
	}

	return "other"
}
