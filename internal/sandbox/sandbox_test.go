package sandbox_test

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bornholm/hardness/api"
	"github.com/bornholm/hardness/hostcmd"
	"github.com/bornholm/lightness/internal/sandbox"
)

type response struct {
	OK      bool    `json:"ok"`
	Error   string  `json:"error"`
	Content *string `json:"content"`
	Result  *struct {
		Stdout   string `json:"stdout"`
		Stderr   string `json:"stderr"`
		ExitCode int    `json:"exit_code"`
		TimedOut bool   `json:"timed_out"`
		Commands []struct {
			Args    []string `json:"args"`
			Blocked bool     `json:"blocked"`
		} `json:"commands"`
	} `json:"result"`
	Reads     map[string]string `json:"reads"`
	Mutations map[string]struct {
		Origin      string `json:"origin"`
		ReadVersion string `json:"read_version"`
	} `json:"mutations"`
}

type box struct {
	t *testing.T
	m *sandbox.Module
}

func newBox(t *testing.T, config map[string]any) *box {
	t.Helper()

	b := &box{t: t, m: &sandbox.Module{}}
	if res := b.call(map[string]any{"op": "configure", "config": config}); !res.OK {
		t.Fatalf("configure: %s", res.Error)
	}

	return b
}

func (b *box) call(request map[string]any) response {
	b.t.Helper()

	raw, err := json.Marshal(request)
	if err != nil {
		b.t.Fatalf("%+v", err)
	}

	var res response
	if err := json.Unmarshal(b.m.Handle(raw), &res); err != nil {
		b.t.Fatalf("%+v", err)
	}

	return res
}

// exec runs a script as an actor and returns its exit code and stderr.
// caller sends the requests of the hardness client helpers to the module,
// the content beside the JSON as the page does.
func (b *box) caller() api.Caller {
	return func(req api.Request) (api.Response, error) {
		raw, err := json.Marshal(req)
		if err != nil {
			return api.Response{}, err
		}

		out, payload := b.m.HandleWithPayload(raw, req.Payload)

		var res api.Response
		if err := json.Unmarshal(out, &res); err != nil {
			return api.Response{}, err
		}

		res.Payload = payload

		return res, nil
	}
}

func (b *box) exec(actor, script string) (int, string) {
	b.t.Helper()

	res := b.call(map[string]any{"op": "exec", "actor": actor, "script": script})
	if !res.OK || res.Result == nil {
		b.t.Fatalf("exec %q: %s", script, res.Error)
	}

	return res.Result.ExitCode, res.Result.Stderr
}

func (b *box) write(actor, path, content string) response {
	return b.call(map[string]any{"op": "write_file", "actor": actor, "path": path, "content": content})
}

func (b *box) read(actor, path string) string {
	b.t.Helper()

	res := b.call(map[string]any{"op": "read_file", "actor": actor, "path": path})
	if !res.OK || res.Content == nil {
		b.t.Fatalf("read %s: %s", path, res.Error)
	}

	return *res.Content
}

// mutations lists every way the agent can change an existing file. Each one
// acts on rapport.md, in the working directory.
var mutations = map[string]func(b *box) bool{
	"write_file tool": func(b *box) bool { return b.write("agent", "rapport.md", "écrasé").OK },
	"plugin output":   func(b *box) bool { return b.write("plugin", "rapport.md", "sortie de plugin").OK },
	"remove tool": func(b *box) bool {
		return b.call(map[string]any{"op": "remove", "actor": "agent", "path": "rapport.md"}).OK
	},
	"recursive remove of the parent": func(b *box) bool {
		return b.call(map[string]any{"op": "remove", "actor": "agent", "path": "/home/user", "recursive": true}).OK
	},
	"redirection":                   shell("echo écrasé > rapport.md"),
	"append":                        shell("echo ajout >> rapport.md"),
	"truncation":                    shell(": > rapport.md"),
	"sed in place":                  shell("sed -i s/humaine/agent/ rapport.md"),
	"move away":                     shell("mv rapport.md ailleurs.md"),
	"move over":                     shell("echo neuf > neuf.md && mv neuf.md rapport.md"),
	"move of the folder":            shell("mkdir -p d && mv /home/user /home/autre"),
	"copy over":                     shell("echo neuf > neuf.md && cp neuf.md rapport.md"),
	"rm":                            shell("rm rapport.md"),
	"rm -rf":                        shell("rm -rf /home/user"),
	"tee":                           shell("echo écrasé | tee rapport.md"),
	"tee -a":                        shell("echo ajout | tee -a rapport.md"),
	"touch":                         shell("touch rapport.md"),
	"chmod":                         shell("chmod 600 rapport.md"),
	"here document":                 shell("cat > rapport.md <<FIN\nécrasé\nFIN"),
	"subshell":                      shell("(echo écrasé > rapport.md)"),
	"pipeline stage":                shell("echo écrasé | cat > rapport.md"),
	"read then write in one script": shell("cat rapport.md > /dev/null; echo écrasé > rapport.md"),
	"script file":                   shell("echo 'echo écrasé > rapport.md' > s.sh && sh s.sh"),
	// awk and xargs, which hardness v0.4.0 brought, write and start
	// commands through the shell, so through the guard.
	"awk print to the file": shell(`awk 'BEGIN { print "écrasé" > "rapport.md" }'`),
	"awk system":            shell(`awk 'BEGIN { exit system("echo écrasé > rapport.md") }'`),
	"awk pipe to a command": shell(`awk 'BEGIN { print "écrasé" | "tee rapport.md"; exit close("tee rapport.md") }'`),
	"xargs rm":              shell("echo rapport.md | xargs rm"),
}

func shell(script string) func(b *box) bool {
	return func(b *box) bool {
		code, _ := b.exec("agent", script)

		return code == 0
	}
}

// WAR-01 and AC-06: every mutation path is refused without a read of the
// current version, and allowed after one.
func TestWriteAfterRead_EveryMutationPath(t *testing.T) {
	const recent = "version humaine\n"

	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			t.Run("never read", func(t *testing.T) {
				b := newBox(t, nil)
				b.write("human", "rapport.md", recent)

				if mutate(b) {
					t.Errorf("the mutation went through without a read")
				}

				if got := b.read("human", "rapport.md"); got != recent {
					t.Errorf("the file was altered: %q", got)
				}
			})

			t.Run("read, then changed by the user", func(t *testing.T) {
				b := newBox(t, nil)
				b.write("human", "rapport.md", "v1\n")
				b.read("agent", "rapport.md")
				b.write("human", "rapport.md", recent)

				if mutate(b) {
					t.Errorf("the mutation went through on a stale read")
				}

				if got := b.read("human", "rapport.md"); got != recent {
					t.Errorf("the recent version was altered: %q", got)
				}
			})

			t.Run("read in its current version", func(t *testing.T) {
				b := newBox(t, nil)
				b.write("human", "rapport.md", recent)
				b.read("agent", "rapport.md")

				if !mutate(b) {
					t.Errorf("the mutation was refused after a fresh read")
				}
			})
		})
	}
}

func TestWriteAfterRead_WhatCountsAsARead(t *testing.T) {
	big := strings.Repeat("ligne de remplissage\n", 20000)

	cases := map[string]struct {
		script string
		counts bool
	}{
		"cat":                  {"cat rapport.md", true},
		"grep":                 {"grep -c ligne rapport.md", true},
		"input redirection":    {"cat < rapport.md", true},
		"ls -l":                {"ls -l rapport.md", false},
		"test -f":              {"test -f rapport.md", false},
		"head of a large file": {"head -n 1 rapport.md", false},
		"find":                 {"find . -name rapport.md", false},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			b := newBox(t, nil)
			b.write("human", "rapport.md", big)

			if code, stderr := b.exec("agent", c.script+" > /dev/null"); code != 0 {
				t.Fatalf("%s failed: %s", c.script, stderr)
			}

			allowed := b.write("agent", "rapport.md", "écrasé").OK
			if allowed != c.counts {
				t.Errorf("after %q, a write allowed = %v, expected %v", c.script, allowed, c.counts)
			}
		})
	}
}

// WAR-03.
func TestWriteAfterRead_CreationAndHuman(t *testing.T) {
	b := newBox(t, nil)

	// The agent creates, then keeps working on what it wrote.
	if code, stderr := b.exec("agent", "mkdir -p out && echo a > out/neuf.txt && echo b >> out/neuf.txt && sed -i s/a/A/ out/neuf.txt"); code != 0 {
		t.Fatalf("the agent could not create and extend its own file: %s", stderr)
	}

	if got := b.read("human", "out/neuf.txt"); got != "A\nb\n" {
		t.Errorf("unexpected content %q", got)
	}

	// The human needs no read, whatever the path of mutation.
	b.write("human", "rapport.md", "v1")

	if code, stderr := b.exec("human", "echo v2 > rapport.md && mv rapport.md r.md && rm out/neuf.txt"); code != 0 {
		t.Fatalf("the human terminal was held to a read: %s", stderr)
	}

	// A human read does not count for the agent.
	b.read("human", "r.md")

	if b.write("agent", "r.md", "x").OK {
		t.Errorf("a human read counted as an agent read")
	}

	// The refusal tells the agent what to do.
	res := b.write("agent", "r.md", "x")
	if !strings.Contains(res.Error, "read it before changing it") {
		t.Errorf("the refusal does not ask for a read: %q", res.Error)
	}
}

// CTX-03: the reads are data, saved and loaded with the workspace state.
func TestReadsSurviveARestart(t *testing.T) {
	b := newBox(t, nil)
	b.write("human", "rapport.md", "v1")
	b.read("agent", "rapport.md")

	snapshot, contents, err := api.ReadSnapshot(b.caller())
	if err != nil {
		t.Fatalf("%+v", err)
	}

	reads := b.call(map[string]any{"op": "war_state"}).Reads

	if len(reads) != 1 || reads["/home/user/rapport.md"] == "" {
		t.Fatalf("unexpected reads: %v", reads)
	}

	// A new module, as after a crash of the worker.
	restarted := newBox(t, nil)
	if _, err := api.Restore(restarted.caller(), snapshot, contents); err != nil {
		t.Fatalf("restore failed: %+v", err)
	}

	if got := restarted.read("human", "rapport.md"); got != "v1" {
		t.Errorf("the restored file holds %q", got)
	}

	// Loading the files is not a change by anybody.
	if taken := restarted.call(map[string]any{"op": "war_take"}).Mutations; len(taken) != 0 {
		t.Errorf("a restore was reported as mutations: %v", taken)
	}

	if restarted.write("agent", "rapport.md", "x").OK {
		t.Fatalf("without its reads, the agent wrote over a file")
	}

	restarted.call(map[string]any{"op": "war_load", "reads": reads})

	if res := restarted.write("agent", "rapport.md", "v2"); !res.OK {
		t.Errorf("the restored read was not honoured: %s", res.Error)
	}
}

// The mutations tell the server who changed what, and from which version.
func TestMutationsAreReported(t *testing.T) {
	b := newBox(t, nil)
	b.write("human", "a.md", "v1")
	b.write("human", "b.md", "v1")
	b.call(map[string]any{"op": "war_take"})

	b.read("agent", "a.md")
	b.write("agent", "a.md", "v2")
	b.write("agent", "c.md", "neuf")
	b.write("human", "b.md", "v2")
	// A later change by the agent does not replace the first one.
	b.read("agent", "b.md")
	b.write("agent", "b.md", "v3")

	taken := b.call(map[string]any{"op": "war_take"}).Mutations

	a := taken["/home/user/a.md"]
	if a.Origin != "agent" || a.ReadVersion == "" {
		t.Errorf("a.md: %+v", a)
	}

	if c := taken["/home/user/c.md"]; c.Origin != "agent" || c.ReadVersion != "" {
		t.Errorf("c.md: %+v", c)
	}

	if got := taken["/home/user/b.md"]; got.Origin != "human" {
		t.Errorf("b.md: %+v", got)
	}

	if again := b.call(map[string]any{"op": "war_take"}).Mutations; len(again) != 0 {
		t.Errorf("mutations were reported twice: %v", again)
	}
}

// AGT-01 and AGT-02.
func TestBudgetAndCommandPolicy(t *testing.T) {
	b := newBox(t, map[string]any{"timeout_ms": 200, "max_commands": 20, "deny": []string{"rm"}, "max_output_bytes": 64})

	res := b.call(map[string]any{"op": "exec", "actor": "agent", "script": "while true; do :; done"})
	if res.Result == nil || res.Result.ExitCode != 124 || !res.Result.TimedOut {
		t.Errorf("a script out of time: %+v", res.Result)
	}

	res = b.call(map[string]any{"op": "exec", "actor": "agent", "script": "commande_inconnue"})
	if res.Result == nil || res.Result.ExitCode != 127 {
		t.Errorf("an unknown command: %+v", res.Result)
	}

	// The same policy holds for the human terminal.
	for _, actor := range []string{"agent", "human"} {
		res = b.call(map[string]any{"op": "exec", "actor": actor, "script": "echo x > f.txt; rm f.txt"})
		if res.Result == nil || res.Result.ExitCode == 0 {
			t.Errorf("%s ran a denied command: %+v", actor, res.Result)
		}
	}

	// A denied command stays denied behind awk and xargs.
	for name, script := range map[string]string{
		"xargs":      "echo x > g.txt; echo g.txt | xargs rm; test ! -e g.txt",
		"awk system": `echo x > g.txt; awk 'BEGIN { system("rm g.txt") }'; test ! -e g.txt`,
	} {
		res = b.call(map[string]any{"op": "exec", "actor": "agent", "script": script})
		if res.Result == nil || res.Result.ExitCode == 0 {
			t.Errorf("a denied command ran behind %s: %+v", name, res.Result)
		}
	}

	// command -v and which see what may run, not a denied command: the
	// description of shell_exec tells the agent to rely on them.
	res = b.call(map[string]any{"op": "exec", "actor": "agent", "script": "command -v cat >/dev/null && which cat >/dev/null && ! command -v rm && ! which rm"})
	if res.Result == nil || res.Result.ExitCode != 0 {
		t.Errorf("command -v and which do not follow the policy: %+v", res.Result)
	}

	res = b.call(map[string]any{"op": "exec", "actor": "agent", "script": "mkdir -p d/e && rmdir -p d/e && test ! -e d && ls -A"})
	if res.Result == nil || res.Result.ExitCode != 0 {
		t.Errorf("rmdir -p and ls -A: %+v", res.Result)
	}

	res = b.call(map[string]any{"op": "exec", "actor": "agent", "script": "seq 1 1000"})
	if res.Result == nil || len(res.Result.Stdout) > 64 {
		t.Errorf("the output limit was not applied: %d bytes", len(res.Result.Stdout))
	}
}

// AC-06, third path: the output of a server tool is written as the actor
// "plugin", through the guard. It may create a file. It may not replace one
// the agent has not read in its current version.
func TestWriteAfterRead_PluginOutput(t *testing.T) {
	b := newBox(t, nil)
	pdf := []byte("%PDF-1.7\x00\xff binary")

	put := func(actor, path string, data []byte) response {
		return b.call(map[string]any{"op": "write_bytes", "actor": actor, "path": path, "data": data})
	}

	if res := put("plugin", "out/rapport.pdf", pdf); !res.OK {
		t.Fatalf("a plugin could not create a file: %s", res.Error)
	}

	raw := b.call(map[string]any{"op": "read_bytes", "actor": "human", "path": "out/rapport.pdf"})
	if !raw.OK {
		t.Fatalf("read_bytes: %s", raw.Error)
	}

	// The agent reads the report, then the user changes it.
	b.write("human", "rapport.md", "v1")
	b.read("agent", "rapport.md")
	b.write("human", "rapport.md", "v2 de l'utilisateur")

	if res := put("plugin", "rapport.md", pdf); res.OK || !strings.Contains(res.Error, "before changing it") {
		t.Fatalf("the output of a plugin replaced a file changed since it was read: %+v", res)
	}

	if got := b.read("human", "rapport.md"); got != "v2 de l'utilisateur" {
		t.Errorf("the recent version was altered: %q", got)
	}

	// Once the agent has read the current version, the output may go.
	b.read("agent", "rapport.md")

	if res := put("plugin", "rapport.md", pdf); !res.OK {
		t.Errorf("the output of a plugin was refused after a read: %s", res.Error)
	}

	// What it wrote is reported with its origin, for the publication.
	taken := b.call(map[string]any{"op": "war_take"})
	if !strings.Contains(fmt.Sprint(taken.Mutations), "plugin") {
		t.Errorf("the mutation of the plugin is not reported: %+v", taken.Mutations)
	}
}

// A script makes at most shell_tool_calls calls of host commands. The count
// starts again with each script.
func TestHostCallsPerScript(t *testing.T) {
	calls := 0
	b := &box{t: t, m: &sandbox.Module{Host: func(_ context.Context, call hostcmd.Call) hostcmd.Result {
		calls++

		return hostcmd.Result{Stdout: []byte("ligne " + strings.Join(call.Args, " ") + "\n")}
	}}}

	if res := b.call(map[string]any{"op": "configure", "config": map[string]any{"shell_tool_calls": 3}}); !res.OK {
		t.Fatalf("configure: %s", res.Error)
	}

	if res := b.call(map[string]any{"op": "register_commands", "commands": []map[string]any{{"name": "kb", "stdin": true}}}); !res.OK {
		t.Fatalf("register: %s", res.Error)
	}

	res := b.call(map[string]any{"op": "exec", "script": "for i in 1 2 3 4 5; do kb search $i; done | grep -c ligne"})
	if res.Result == nil || strings.TrimSpace(res.Result.Stdout) != "3" || !strings.Contains(res.Result.Stderr, "already made 3 calls") || calls != 3 {
		t.Fatalf("the limit did not apply: %+v, %d calls", res.Result, calls)
	}

	res = b.call(map[string]any{"op": "exec", "script": "kb search again"})
	if res.Result == nil || res.Result.ExitCode != 0 || calls != 4 {
		t.Fatalf("the next script was refused: %+v", res.Result)
	}
}

// hardness starts no call of a host command once the time of the script is
// spent. The server bounds each call by that same time, so a script holds
// it for twice the time at most, whatever shell_tool_calls allows.
func TestHostCallsStopWithTheScript(t *testing.T) {
	calls := 0
	b := &box{t: t, m: &sandbox.Module{Host: func(_ context.Context, _ hostcmd.Call) hostcmd.Result {
		calls++
		// The call outlasts the script, as a slow server would.
		time.Sleep(80 * time.Millisecond)

		return hostcmd.Result{Stdout: []byte("late\n")}
	}}}

	if res := b.call(map[string]any{"op": "configure", "config": map[string]any{"timeout_ms": 50, "shell_tool_calls": 20}}); !res.OK {
		t.Fatalf("configure: %s", res.Error)
	}

	if res := b.call(map[string]any{"op": "register_commands", "commands": []map[string]any{{"name": "kb"}}}); !res.OK {
		t.Fatalf("register: %s", res.Error)
	}

	res := b.call(map[string]any{"op": "exec", "script": "kb one; kb two; kb three"})
	if res.Result == nil || !res.Result.TimedOut {
		t.Fatalf("the script was not stopped: %+v", res.Result)
	}

	if calls != 1 {
		t.Fatalf("%d calls were started, want 1", calls)
	}
}

func TestCommandTaken(t *testing.T) {
	for _, name := range []string{"grep", "cat", "echo", "cd", "help", "unzip", "tar", "xxd"} {
		if !sandbox.CommandTaken(name) {
			t.Errorf("%s is a command of the shell", name)
		}
	}

	// The tools the page fetches on first use are commands like the others,
	// for the description of shell_exec.
	commands := sandbox.Commands()
	for _, name := range []string{"grep", "unzip", "zip", "file", "od"} {
		if !slices.Contains(commands, name) {
			t.Errorf("%s is missing from %v", name, commands)
		}
	}

	if !slices.IsSorted(commands) {
		t.Errorf("%v is not sorted", commands)
	}

	for _, name := range []string{"amx", "crm", "documents"} {
		if sandbox.CommandTaken(name) {
			t.Errorf("%s is free", name)
		}
	}
}

// The module gives the shell no way to run WebAssembly: a script cannot
// start a file as a module, whatever its mode.
func TestNoWebAssemblyModules(t *testing.T) {
	b := newBox(t, nil)

	for _, script := range []string{
		`printf '\0asm\1\0\0\0' > m.wasm && chmod +x m.wasm && ./m.wasm`,
		`printf '\0asm\1\0\0\0' > m.wasm && wasm m.wasm`,
	} {
		res := b.call(map[string]any{"op": "exec", "actor": "agent", "script": script})
		if res.Result == nil || res.Result.ExitCode == 0 {
			t.Errorf("%q ran: %+v", script, res.Result)
		} else {
			t.Logf("%q: exit %d, %s", script, res.Result.ExitCode, strings.TrimSpace(res.Result.Stderr))
		}
	}
}

// The base of a module is read below the files of the workspace: the
// shell reads it, publishes none of it, and Python learns not to write its
// compiled modules beside it.
func TestModuleBase(t *testing.T) {
	b := newBox(t, nil)

	var archive bytes.Buffer

	tw := tar.NewWriter(&archive)
	_ = tw.WriteHeader(&tar.Header{Name: "lang/lib.txt", Mode: 0o644, Size: 7, Typeflag: tar.TypeReg})
	_, _ = tw.Write([]byte("library"))
	_ = tw.Close()

	raw, _ := json.Marshal(map[string]any{"op": "add_base", "path": "/usr/local/lib"})
	if out, _ := b.m.HandleWithPayload(raw, archive.Bytes()); !strings.Contains(string(out), `"ok":true`) {
		t.Fatalf("add_base: %s", out)
	}

	res := b.call(map[string]any{"op": "exec", "actor": "agent", "script": "cat /usr/local/lib/lang/lib.txt; echo \" $PYTHONDONTWRITEBYTECODE$PYTHONUNBUFFERED\""})
	if res.Result == nil || res.Result.Stdout != "library 11\n" {
		t.Fatalf("unexpected result: %+v %s", res.Result, res.Error)
	}

	if mutations := b.call(map[string]any{"op": "war_take"}).Mutations; len(mutations) != 0 {
		t.Errorf("reading the base changed the workspace: %v", mutations)
	}
}

// A change the rule refuses is named in the standard error of the script,
// with its reason: a WebAssembly module only gets an errno. A file read in
// the same script says that the read counts from the next call.
func TestRefusalsAreNamed(t *testing.T) {
	b := newBox(t, nil)
	b.write("human", "rapport.md", "version humaine\n")
	b.write("human", "notes.md", "notes\n")

	_, stderr := b.exec("agent", "cat rapport.md > /dev/null; echo agent > rapport.md; echo agent > notes.md; true")
	for _, want := range []string{
		"lightness: /home/user/rapport.md was not changed: it was read in this same call",
		"lightness: /home/user/notes.md was not changed: this file has not been read",
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("the standard error should say %q:\n%s", want, stderr)
		}
	}

	// The read counted at the end of the call: the next one may write.
	if code, stderr := b.exec("agent", "echo agent > rapport.md"); code != 0 || strings.Contains(stderr, "lightness:") {
		t.Errorf("the write after a read in an earlier call failed: %d %s", code, stderr)
	}

	// Nothing refused, nothing added.
	if _, stderr := b.exec("agent", "echo neuf > neuf.md"); stderr != "" {
		t.Errorf("a script with no refusal got a note: %q", stderr)
	}
}

// A refusal of another request, a write_file for one, says so in its own
// answer: it never reaches the standard error of the next script.
func TestRefusalsStayInTheirRequest(t *testing.T) {
	b := newBox(t, nil)
	b.write("human", "rapport.md", "version humaine\n")

	if b.write("agent", "rapport.md", "écrasé").OK {
		t.Fatalf("the write of a file never read was allowed")
	}

	if _, stderr := b.exec("agent", "echo neuf > neuf.md"); stderr != "" {
		t.Errorf("the refusal of a write_file reached the next script: %q", stderr)
	}

	// A note after a standard error with no final newline starts a line.
	_, stderr := b.exec("agent", "echo agent > rapport.md; printf partiel >&2")
	if !strings.Contains(stderr, "partiel\nlightness: /home/user/rapport.md") {
		t.Errorf("the note should start its own line: %q", stderr)
	}
}

// A script that tries many files gets a bounded list.
func TestRefusalsAreBounded(t *testing.T) {
	b := newBox(t, nil)
	script := ""
	for i := 0; i < 30; i++ {
		b.write("human", fmt.Sprintf("f%02d.md", i), "humain\n")
		script += fmt.Sprintf("echo agent > f%02d.md; ", i)
	}

	_, stderr := b.exec("agent", script+"true")
	if got := strings.Count(stderr, "was not changed:"); got != 20 {
		t.Errorf("expected 20 files named, got %d", got)
	}
	if !strings.Contains(stderr, "lightness: 10 more files were not changed") {
		t.Errorf("the others should be counted: %s", stderr)
	}
}
