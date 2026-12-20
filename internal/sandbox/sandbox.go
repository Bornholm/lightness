// Package sandbox is the shell session the browser runs: a hardness session
// on a guarded filesystem, driven by JSON requests.
//
// It speaks the protocol of hardness, with four additions. Every request
// may name its actor, three requests give access to what the guard knows
// (war_state, war_load and war_take), write_bytes writes a file that is not
// text, and the configuration may bound the calls of host commands one exec
// request makes (shell_tool_calls). The package has no WebAssembly in it, so
// the server tests exercise the exact code the browser runs.
package sandbox

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"strings"

	"github.com/bornholm/hardness/api"
	"github.com/bornholm/hardness/hostcmd"
	"github.com/bornholm/hardness/vfs"
	"github.com/bornholm/hardness/wasi"
	"github.com/bornholm/lightness/internal/guardfs"
	"github.com/bornholm/lightness/internal/war"
)

// Env is what every session exports. Python would write the compiled form
// of each module it imports beside it, so into the workspace when the
// module is in a base, and would hold back what print writes.
var Env = []string{"PYTHONDONTWRITEBYTECODE=1", "PYTHONUNBUFFERED=1"}

// Module holds one session. Requests are handled one at a time.
type Module struct {
	// Host runs the commands the page registers. Nil outside WebAssembly.
	Host hostcmd.Func
	// Modules runs the WebAssembly modules a script starts. Nil outside
	// WebAssembly: the shell then refuses them.
	Modules wasi.Host

	session *api.Session
	guard   *guardfs.FS
	// maxHostCalls bounds the calls of host commands of one exec request,
	// hostCalls counts them. Zero means no bound.
	maxHostCalls int
	hostCalls    int
}

// head is what the module reads of a request before the session does.
type head struct {
	Op      string            `json:"op"`
	Version int               `json:"v"`
	Actor   string            `json:"actor"`
	Config  *api.Config       `json:"config"`
	Reads   map[string]string `json:"reads"`
	// Path and Data are read for write_bytes.
	Path string `json:"path"`
	Data []byte `json:"data"`
}

// extraConfig is what lightness adds to the configuration of hardness.
type extraConfig struct {
	// ShellToolCalls bounds the calls of host commands, the server tools,
	// that one script makes.
	ShellToolCalls int `json:"shell_tool_calls"`
}

// warResponse answers the requests about the guard.
type warResponse struct {
	Version   int                         `json:"v"`
	OK        bool                        `json:"ok"`
	Reads     map[string]string           `json:"reads,omitempty"`
	Mutations map[string]guardfs.Mutation `json:"mutations,omitempty"`
}

// Handle runs one JSON request and returns the JSON response.
func (m *Module) Handle(raw []byte) []byte {
	out, _ := m.HandleWithPayload(raw, nil)

	return out
}

// HandleWithPayload is Handle for the requests and responses that carry raw
// bytes besides their JSON: the content a restore_write request writes, and
// the one a read_chunk request reads. The payload returned stays valid until
// the next request.
func (m *Module) HandleWithPayload(raw, payload []byte) ([]byte, []byte) {
	var h head
	// A request the session cannot decode is answered by the session.
	_ = json.Unmarshal(raw, &h)

	if m.session == nil {
		configure := h.Op == "configure"
		if configure && h.Version != 0 && h.Version != api.ProtocolVersion {
			return failure(fmt.Sprintf("unsupported protocol version %d: this module speaks version %d", h.Version, api.ProtocolVersion)), nil
		}

		opts := api.Options{}
		if configure && h.Config != nil {
			opts = h.Config.Options()

			var extra struct {
				Config extraConfig `json:"config"`
			}
			if err := json.Unmarshal(raw, &extra); err == nil && extra.Config.ShellToolCalls > 0 {
				m.maxHostCalls = extra.Config.ShellToolCalls
			}
		}

		m.guard = guardfs.New(vfs.NewMemory(vfs.MemoryOptions{MaxBytes: opts.MaxBytes, MaxFiles: opts.MaxFiles}))
		// The session creates its home directory and /tmp: that is the
		// application setting up, not the agent.
		m.guard.SetActor(war.System)

		opts.FS = m.guard
		opts.Shell.Env = append(opts.Shell.Env, Env...)

		if m.Host != nil {
			opts.Host = m.host
		}

		// A module reaches the files through WASI calls the shell serves
		// from opts.FS: the guard sees its writes as those of the script.
		opts.Modules = m.Modules

		session, err := api.NewSession(opts)
		if err != nil {
			m.guard = nil

			return failure("could not create the session: " + err.Error()), nil
		}

		m.session = session

		if configure {
			return encode(api.Response{Version: api.ProtocolVersion, OK: true, Dir: session.Shell().Dir()}), nil
		}
	}

	switch h.Op {
	case "war_state":
		return encode(warResponse{Version: api.ProtocolVersion, OK: true, Reads: m.guard.Reads()}), nil
	case "war_load":
		m.guard.LoadReads(h.Reads)

		return encode(warResponse{Version: api.ProtocolVersion, OK: true}), nil
	case "war_take":
		return encode(warResponse{Version: api.ProtocolVersion, OK: true, Mutations: m.guard.TakeMutations()}), nil
	}

	m.guard.SetActor(actorOf(h))

	if h.Op == "write_bytes" {
		out := m.writeBytes(h)
		m.guard.EndRequest()

		return out, nil
	}

	// The bound on calls of server tools is per script.
	if h.Op == "exec" {
		m.hostCalls = 0
	}

	out, answer := m.session.HandleJSONWithPayload(raw, payload)
	if h.Op == "exec" {
		out = withRefusals(out, m.guard.TakeRefusals())
	}
	// What this request read counts from the next one on.
	m.guard.EndRequest()

	return out, answer
}

// maxRefusalNotes bounds the files a script's standard error names: past it,
// one line counts the others.
const maxRefusalNotes = 20

// withRefusals adds to the standard error of a script the files the rule
// kept it from changing, and why. A WebAssembly module only gets an errno,
// and prints "permission denied" at best.
func withRefusals(out []byte, refusals []guardfs.Refusal) []byte {
	if len(refusals) == 0 {
		return out
	}

	var response api.Response
	if err := json.Unmarshal(out, &response); err != nil || response.Result == nil {
		return out
	}

	var notes strings.Builder
	if stderr := response.Result.Stderr; stderr != "" && !strings.HasSuffix(stderr, "\n") {
		notes.WriteString("\n")
	}

	for i, refusal := range refusals {
		if i == maxRefusalNotes {
			fmt.Fprintf(&notes, "lightness: %d more files were not changed, for the same reasons\n", len(refusals)-i)

			break
		}

		reason := refusal.Err.Error()
		if refusal.ReadHere {
			reason = "it was read in this same call, and a read counts from the next call on, once its output reached you: change it in another call"
		}

		fmt.Fprintf(&notes, "lightness: %s was not changed: %s\n", refusal.Path, reason)
	}

	response.Result.Stderr += notes.String()

	return encode(response)
}

// host hands a call of a host command to the page, within the bound of the
// script.
func (m *Module) host(ctx context.Context, call hostcmd.Call) hostcmd.Result {
	if m.maxHostCalls > 0 && m.hostCalls >= m.maxHostCalls {
		return hostcmd.Result{
			Stderr:   []byte(fmt.Sprintf("%s: this script already made %d calls of server tools, the most it may make\n", call.Name, m.maxHostCalls)),
			ExitCode: 1,
		}
	}

	m.hostCalls++

	return m.Host(ctx, call)
}

// writeBytes writes a file that is not text: a PDF a server tool rendered, a
// picture the user dropped. It goes through the guard like any other write,
// so the output of a plugin cannot replace a file the agent has not read in
// its current version.
func (m *Module) writeBytes(h head) []byte {
	if h.Path == "" {
		return failure("write_bytes: missing path")
	}

	target := h.Path
	if !path.IsAbs(target) {
		target = path.Join(m.session.Shell().Dir(), target)
	}

	target = vfs.Clean(target)

	if err := vfs.MkdirAll(m.guard, path.Dir(target), 0o755); err != nil {
		return failure(err.Error())
	}

	if err := vfs.WriteFile(m.guard, target, h.Data, 0o644); err != nil {
		return failure(err.Error())
	}

	return encode(api.Response{Version: api.ProtocolVersion, OK: true, Dir: m.session.Shell().Dir()})
}

// actorOf names who a request acts for. Requests that move the whole state
// around are the application's; every other request is the agent's unless it
// says otherwise, the agent being the actor with the fewest rights.
func actorOf(h head) war.Actor {
	switch h.Op {
	case "snapshot", "changes", "read_chunk", "restore_begin", "restore_write", "restore_commit", "configure", "register_commands":
		return war.System
	default:
		return war.ParseActor(h.Actor)
	}
}

func encode(v any) []byte {
	out, err := json.Marshal(v)
	if err != nil {
		return failure("could not encode the response")
	}

	return out
}

func failure(message string) []byte {
	out, _ := json.Marshal(api.Response{Version: api.ProtocolVersion, Error: message})

	return out
}
