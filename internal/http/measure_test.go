package http_test

import (
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	pluginadapter "github.com/bornholm/lightness/internal/adapter/plugin"
	httpserver "github.com/bornholm/lightness/internal/http"
	"github.com/bornholm/lightness/internal/testkit"
)

// timed runs fn n times and logs the median and the 95th percentile.
func timed(t *testing.T, name string, n int, fn func(i int)) {
	t.Helper()

	durations := make([]time.Duration, 0, n)

	for i := range n {
		start := time.Now()

		fn(i)

		durations = append(durations, time.Since(start))
	}

	slices.Sort(durations)

	t.Logf("%-46s median %8s   p95 %8s   (n=%d)", name,
		durations[n/2].Round(10*time.Microsecond), durations[(n*95)/100].Round(10*time.Microsecond), n)
}

// TestMeasure times what a person waits for on the server side: opening a
// workspace, publishing, a step through the relay and a plugin call. The
// model answers at once, so a step is the cost the relay adds. It runs on
// SQLite and a local directory, with LIGHTNESS_MEASURE=1: these are
// figures to compare from one change to the next, not a test.
func TestMeasure(t *testing.T) {
	if os.Getenv("LIGHTNESS_MEASURE") == "" {
		t.Skip("set LIGHTNESS_MEASURE=1 to measure")
	}

	plugins := realPlugins(t, map[string]string{"render-pdf": "render-pdf", "wordcount": "wordcount"})

	a := newAgentApp(t, 32000, func(opts *httpserver.Options) {
		opts.Conversations.Remote = &pluginadapter.Remote{Supervisor: plugins}
	})
	a.allowRemote("documents.render_pdf", "text.word_count")

	chunk := strings.Repeat("0123456789abcdef", 640) // 10 KiB

	timed(t, "publish 10 files of 10 KiB (blobs and commit)", 30, func(i int) {
		files := map[string]string{}
		for f := range 10 {
			files[fmt.Sprintf("data/%02d.txt", f)] = fmt.Sprintf("%d-%d-%s", i, f, chunk)
		}

		a.publish(files)
	})

	timed(t, "publish 1 file of 1 KiB", 50, func(i int) {
		a.publish(map[string]string{"note.md": fmt.Sprintf("%d %s", i, chunk[:1024])})
	})

	// A conversation of forty turns before the session is read.
	a.llm.Respond = func(testkit.LLMCall) testkit.Reply {
		return testkit.Reply{Content: "Réponse du modèle. " + chunk[:400]}
	}

	timed(t, "turn start and one step (relay, no tool)", 40, func(i int) {
		a.step(a.start(fmt.Sprintf("Question %d %s", i, chunk[:200])))
	})

	timed(t, "open: session with 80 messages", 50, func(int) { a.session("tab") })

	timed(t, "open: manifest of 11 files", 50, func(int) { manifestOf(t, a.client, a.ws) })

	timed(t, "open: workspace list", 50, func(int) {
		if status, _ := a.client.Raw(http.MethodGet, "/api/workspaces", nil); status != http.StatusOK {
			t.Fatalf("list answered %d", status)
		}
	})

	invoke := func(tool, arguments string) func(int) {
		return func(i int) {
			id := fmt.Sprintf("m%d", i)
			a.llm.Script(testkit.Reply{ToolCalls: []testkit.ReplyToolCall{{ID: id, Name: tool, Arguments: arguments}}})

			turn := a.start("Outil")
			a.step(turn)

			start := time.Now()

			if status, out := a.invoke(turn, id, false); status != http.StatusOK || out.Message.ToolStatus != "ok" {
				t.Fatalf("%s answered %d %+v", tool, status, out.Message)
			}

			pluginTimes = append(pluginTimes, time.Since(start))

			a.step(turn)
		}
	}

	report := func(name string, n int, fn func(int)) {
		pluginTimes = pluginTimes[:0]

		for i := range n {
			fn(i)
		}

		slices.Sort(pluginTimes)
		t.Logf("%-46s median %8s   p95 %8s   (n=%d)", name,
			pluginTimes[n/2].Round(10*time.Microsecond), pluginTimes[(n*95)/100].Round(10*time.Microsecond), n)
	}

	report("plugin call: text.word_count", 30, invoke("text_word_count", `{"text":"un deux trois quatre"}`))
	report("plugin call: documents.render_pdf (1 page)", 20, invoke("documents_render_pdf", `{"markdown":"# Rapport\n\nChiffre d'affaires en hausse.","title":"Rapport"}`))
}

// pluginTimes holds the calls of one measure: only the call is timed, not
// the turn around it.
var pluginTimes []time.Duration
