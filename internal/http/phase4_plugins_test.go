package http_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	pluginadapter "github.com/bornholm/lightness/internal/adapter/plugin"
	httpserver "github.com/bornholm/lightness/internal/http"
	supervisor "github.com/bornholm/lightness/internal/plugin"
	"github.com/bornholm/lightness/internal/testkit"
)

// realPlugins builds the given plugins and starts a supervisor on them.
func realPlugins(t *testing.T, binaries map[string]string) *supervisor.Supervisor {
	t.Helper()

	bin := t.TempDir()

	build := exec.Command("go", append([]string{"build", "-trimpath", "-o", bin + string(os.PathSeparator)}, "./render-pdf", "./examples/...")...)
	build.Dir = filepath.Join("..", "..", "plugins")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")

	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building the plugins: %v\n%s", err, out)
	}

	descriptors := t.TempDir()

	for id, binary := range binaries {
		path := filepath.Join(bin, binary)

		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("%+v", err)
		}

		sum := sha256.Sum256(data)
		descriptor := fmt.Sprintf(`{"id": %q, "path": %q, "sha256": %q, "version": "test", "destinations": ["crm.exemple.fr"]}`, id, path, hex.EncodeToString(sum[:]))

		if err := os.WriteFile(filepath.Join(descriptors, id+".json"), []byte(descriptor), 0o600); err != nil {
			t.Fatalf("%+v", err)
		}
	}

	// The socket of a plugin lives under this directory and its path is
	// bounded: the directory of the test would be too long.
	short, err := os.MkdirTemp("", "p")
	if err != nil {
		t.Fatalf("%+v", err)
	}

	t.Cleanup(func() { _ = os.RemoveAll(short) })

	launch := func(insecure bool) *supervisor.Supervisor {
		plugins := supervisor.New(supervisor.Options{Dir: descriptors, TempDir: short, InsecureDev: insecure, Logger: slog.New(slog.DiscardHandler)})
		if err := plugins.Start(t.Context()); err != nil {
			t.Fatalf("%+v", err)
		}

		return plugins
	}

	plugins := launch(false)

	for _, status := range plugins.Plugins() {
		if status.State != supervisor.StateReady {
			// This host cannot confine a plugin: the chain is still
			// worth testing, and the log says what was not.
			t.Logf("plugin %s is %s (%s): running without isolation", status.ID, status.State, status.Reason)

			_ = plugins.Close()
			plugins = launch(true)

			break
		}
	}

	t.Cleanup(func() { _ = plugins.Close() })

	return plugins
}

// AC-10 and AC-12, with real plugin processes: the PDF comes back to the
// tab, a plugin that dies leaves the chat usable, and a second tool built
// with the SDK alone is offered by a policy change only.
func TestAC10_RealPlugins(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the plugins")
	}

	plugins := realPlugins(t, map[string]string{"render-pdf": "render-pdf", "crash": "crash", "wordcount": "wordcount"})

	a := newAgentApp(t, 8000, func(opts *httpserver.Options) {
		opts.Conversations.Remote = &pluginadapter.Remote{Supervisor: plugins}
	})
	a.allowRemote("documents.render_pdf", "test.crash")

	a.llm.Script(testkit.Reply{ToolCalls: []testkit.ReplyToolCall{{ID: "c1", Name: "documents_render_pdf", Arguments: `{"markdown":"# Rapport\n\nChiffre d'affaires en hausse à l'été.","title":"Rapport"}`}}})

	turn := a.start("Rends le rapport en PDF")
	a.step(turn)

	status, out := a.invoke(turn, "c1", false)
	if status != http.StatusOK || out.Message.ToolStatus != "ok" || len(out.Files) != 1 {
		t.Fatalf("the render answered %d %+v", status, out.Message)
	}

	if pdf := out.Files[0]; !strings.HasPrefix(string(pdf.Data), "%PDF-") || len(pdf.Data) < 1000 || !strings.HasSuffix(pdf.Name, ".pdf") {
		t.Fatalf("unexpected file %q of %d bytes", pdf.Name, len(pdf.Data))
	}

	// The trace of the call carries the identifier the plugin was given.
	entries, err := a.Store.ListAudit(t.Context(), 10)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	correlated := false
	for _, entry := range entries {
		correlated = correlated || (entry.Action == "tool.invoke" && entry.Target == "documents_render_pdf" && entry.CorrelationID != "")
	}

	if !correlated {
		t.Fatalf("the audit entry of the call has no correlation identifier: %+v", entries)
	}

	a.llm.Script(testkit.Reply{Content: "Voilà."})
	a.step(turn)

	// Arguments the schema refuses never reach the plugin.
	a.llm.Script(testkit.Reply{ToolCalls: []testkit.ReplyToolCall{{ID: "c2", Name: "documents_render_pdf", Arguments: `{"markdown":42}`}}})

	invalid := a.start("Encore")
	a.step(invalid)

	if status, out := a.invoke(invalid, "c2", false); status != http.StatusOK || out.Message.ToolStatus != "error" || !strings.Contains(out.Message.Content, "refused before the tool ran") {
		t.Fatalf("invalid arguments answered %d %+v", status, out.Message)
	}

	a.llm.Script(testkit.Reply{Content: "Pardon."})
	a.step(invalid)

	// The plugin dies during the call. This one declares an effect
	// outside the instance: the user agrees first, and what the action
	// did is then unknown.
	a.llm.Script(testkit.Reply{ToolCalls: []testkit.ReplyToolCall{{ID: "c3", Name: "test_crash", Arguments: `{}`}}})

	crashed := a.start("Plante")
	a.step(crashed)

	if status, out := a.invoke(crashed, "c3", false); status != http.StatusConflict || out.Error.Error.Code != "confirmation_required" {
		t.Fatalf("an unconfirmed external action answered %d", status)
	}

	status, out = a.invoke(crashed, "c3", true)
	if status != http.StatusOK || out.Message.ToolStatus != "unknown" || len(out.Files) != 0 {
		t.Fatalf("the crash answered %d %+v", status, out.Message)
	}

	for _, status := range plugins.Plugins() {
		if status.ID == "crash" && status.IncidentID == "" {
			t.Errorf("the crash left no incident: %+v", status.State)
		}
	}

	a.llm.Script(testkit.Reply{Content: "L'outil est indisponible."})

	if done := a.step(crashed); done.Turn.Status != "done" {
		t.Fatalf("the chat is not usable after the crash: %.300s", done.Raw)
	}

	if revision := lease(t, a.client, a.ws, "tab", true).Revision; revision != 1 {
		t.Errorf("something was published: revision %d", revision)
	}

	// AC-12: the second tool exists already. A policy offers it.
	offered := func() bool {
		for _, tool := range a.session4("tab").Tools {
			if tool.Spec.Name == "text_word_count" {
				return true
			}
		}

		return false
	}

	if offered() {
		t.Fatalf("a tool no policy allows is offered")
	}

	a.allowRemote("text.word_count")

	if !offered() {
		t.Fatalf("the second tool is not offered once the policy allows it")
	}
}
