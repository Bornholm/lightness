package http_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	pluginadapter "github.com/bornholm/lightness/internal/adapter/plugin"
	httpserver "github.com/bornholm/lightness/internal/http"
	"github.com/bornholm/lightness/internal/testkit"
)

// The tools of a plugin can be commands of the conversation: offered by the
// policy of their tool, they show their answer to the user, or send it to
// the agent.
func TestPluginCommands(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the plugins")
	}

	plugins := realPlugins(t, map[string]string{"wordcount": "wordcount"})

	a := newAgentApp(t, 64000, func(opts *httpserver.Options) {
		opts.Conversations.Remote = &pluginadapter.Remote{Supervisor: plugins}
	})

	listed := func() string {
		t.Helper()

		var out commandsSession

		_, body := a.client.Raw(http.MethodGet, "/api/workspaces/"+a.ws+"/commands", nil)
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("%v", err)
		}

		var names []string
		for _, command := range out.Commands {
			names = append(names, fmt.Sprintf("%s:%s:%v", command.Source, command.Name, command.Sends))
		}

		return strings.Join(names, " ")
	}

	run := func(name, args string) (int, []byte) {
		return a.client.Raw(http.MethodPost, "/api/workspaces/"+a.ws+"/commands/"+name, map[string]string{"args": args})
	}

	// Without the right to the tool, no command.
	if got := listed(); got != "" {
		t.Fatalf("commands offered without the right to their tool: %s", got)
	}

	if status, _ := run("wordcount", "un deux"); status != http.StatusNotFound {
		t.Errorf("a command without the right to its tool answered %d", status)
	}

	a.allowRemote("text.word_count", "text.stats_for_agent")

	if got := listed(); got != "plugin:textstats:true plugin:wordcount:false" {
		t.Fatalf("the commands of the plugin: %s", got)
	}

	// /wordcount: the answer is for the user, nothing goes to the agent.
	status, body := run("wordcount", "Bonjour à tous\nles élèves")

	var answer struct {
		Notice string `json:"notice"`
	}
	mustDecode(t, body, &answer)

	if status != http.StatusOK || answer.Notice != `{"characters":25,"lines":2,"words":5}` {
		t.Fatalf("/wordcount answered %d %s", status, body)
	}

	if calls := len(a.llm.Calls()); calls != 0 {
		t.Errorf("/wordcount reached the model: %d requests", calls)
	}

	// The call is in the audit log.
	entries, err := a.Store.ListAudit(t.Context(), 10)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	audited := false
	for _, entry := range entries {
		audited = audited || (entry.Action == "command.run" && entry.Target == "/wordcount text.word_count" && entry.Status == "ok" && entry.CorrelationID != "")
	}

	if !audited {
		t.Errorf("no audit entry for /wordcount: %+v", entries)
	}

	// A command that sends is not run apart.
	if status, _ := run("textstats", "un deux"); status != http.StatusUnprocessableEntity {
		t.Errorf("/textstats ran apart: %d", status)
	}

	// /textstats: what the tool returns is the user's message.
	a.llm.Script(testkit.Reply{Content: "C'est court."})

	status, body = a.client.Raw(http.MethodPost, "/api/workspaces/"+a.ws+"/turns", map[string]any{"content": "/textstats un deux trois", "holder": "tab", "command": true})
	if status != http.StatusCreated {
		t.Fatalf("/textstats answered %d %s", status, body)
	}

	var started struct {
		Turn    turnOut `json:"turn"`
		Message struct {
			Content string `json:"content"`
			Command string `json:"command"`
		} `json:"message"`
	}
	mustDecode(t, body, &started)

	if started.Message.Command != "/textstats un deux trois" || !strings.HasPrefix(started.Message.Content, "A text of mine has 3 words, 13 characters and 1 lines.") {
		t.Errorf("the message of /textstats: %+v", started.Message)
	}

	// While a turn is open, neither kind of command runs its tool.
	if status, _ := run("wordcount", "un"); status != http.StatusConflict {
		t.Errorf("/wordcount during a turn answered %d", status)
	}

	if status, _ := a.client.Raw(http.MethodPost, "/api/workspaces/"+a.ws+"/turns", map[string]any{"content": "/textstats un", "holder": "tab", "command": true}); status != http.StatusConflict {
		t.Errorf("/textstats during a turn answered %d", status)
	}

	a.step(started.Turn.ID)

	// A command of the workspace with the same name hides the plugin's.
	a.publish(map[string]string{"commands/wordcount.md": "Compte les mots de : $ARGUMENTS\n"})

	if got := listed(); got != "workspace:wordcount:true plugin:textstats:true" {
		t.Fatalf("the commands with one hidden: %s", got)
	}

	if status, _ := run("wordcount", "un"); status != http.StatusUnprocessableEntity {
		t.Errorf("a hidden command of a plugin answered %d", status)
	}
}
