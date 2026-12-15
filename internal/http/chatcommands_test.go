package http_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	httpserver "github.com/bornholm/lightness/internal/http"
	"github.com/bornholm/lightness/internal/testkit"
)

type commandsSession struct {
	Commands []struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Hint        string `json:"hint"`
		Source      string `json:"source"`
		Sends       bool   `json:"sends"`
	} `json:"commands"`
	Messages []struct {
		Content string `json:"content"`
		Command string `json:"command"`
	} `json:"messages"`
}

// TestChatCommands covers the commands that become a message: from the
// directory of definitions, turned on by an administrator, and from the
// files of the workspace, which come first.
func TestChatCommands(t *testing.T) {
	dir := t.TempDir()
	a := newAgentApp(t, 64000, func(opts *httpserver.Options) { opts.Definitions.Dir = dir })
	admin := a.Login(testkit.Verified(testkit.AdminEmail))

	writeDefinition(t, filepath.Join(dir, "commands", "review.md"), "---\ndescription: Relit un fichier\nargument-hint: <fichier>\n---\nRelis $ARGUMENTS et liste les fautes.\n")
	writeDefinition(t, filepath.Join(dir, "commands", "plan.md"), "Fais un plan.\n\nEn trois parties.\n")
	writeDefinition(t, filepath.Join(dir, "commands", "reset.md"), "Ne remplace rien.\n")
	writeDefinition(t, filepath.Join(dir, "commands", "notes.txt"), "pas une commande")

	// A command named like a built-in one makes the directory invalid.
	if kind := admin.Form("/admin/definitions/sync", nil).Request.URL.Query().Get("kind"); kind == "ok" {
		t.Fatalf("a directory with commands/reset.md was applied")
	}

	if _, page := admin.Raw(http.MethodGet, "/admin/definitions", nil); !strings.Contains(string(page), "/reset est une commande de base") {
		t.Errorf("the refusal does not say why")
	}

	if err := os.Remove(filepath.Join(dir, "commands", "reset.md")); err != nil {
		t.Fatal(err)
	}

	if kind := admin.Form("/admin/definitions/sync", nil).Request.URL.Query().Get("kind"); kind != "ok" {
		t.Fatalf("the synchronization was refused")
	}

	session := func() commandsSession {
		t.Helper()

		var out commandsSession

		_, body := a.client.Raw(http.MethodGet, "/api/workspaces/"+a.ws+"/session?holder=tab", nil)
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("%v", err)
		}

		return out
	}

	names := func() string {
		var out []string
		for _, command := range session().Commands {
			out = append(out, command.Source+":"+command.Name)
		}

		return strings.Join(out, " ")
	}

	// A new command arrives turned off.
	if got := names(); got != "" {
		t.Fatalf("commands offered before they were turned on: %s", got)
	}

	admin.Form("/admin/definitions/command/enable", url.Values{"key": {"review"}})
	admin.Form("/admin/definitions/command/enable", url.Values{"key": {"plan"}})

	if _, page := admin.Raw(http.MethodGet, "/admin/commands", nil); !strings.Contains(string(page), "/review") || !strings.Contains(string(page), "Relis $ARGUMENTS") {
		t.Errorf("the administration does not list the commands")
	}

	if got := names(); got != "definition:plan definition:review" {
		t.Fatalf("the commands offered: %s", got)
	}

	if listed := session().Commands; listed[0].Description != "Fais un plan." || listed[1].Hint != "<fichier>" {
		t.Errorf("descriptions and hints: %+v", listed)
	}

	// The command becomes its text, with the arguments in place.
	start := func(content string) (int, []byte) {
		return a.client.Raw(http.MethodPost, "/api/workspaces/"+a.ws+"/turns", map[string]any{"content": content, "holder": "tab", "command": true})
	}

	a.llm.Script(testkit.Reply{Content: "relu"})

	status, body := start("/review rapport.md")
	if status != http.StatusCreated {
		t.Fatalf("the command answered %d %s", status, body)
	}

	var started struct {
		Turn    turnOut `json:"turn"`
		Message struct {
			Content string `json:"content"`
			Command string `json:"command"`
		} `json:"message"`
	}
	mustDecode(t, body, &started)

	if started.Message.Content != "Relis rapport.md et liste les fautes." || started.Message.Command != "/review rapport.md" {
		t.Errorf("the message of the command: %+v", started.Message)
	}

	a.step(started.Turn.ID)

	if sent := fmt.Sprint(a.sent(len(a.llm.Calls()) - 1)); !strings.Contains(sent, "Relis rapport.md et liste les fautes.") || strings.Contains(sent, "/review") {
		t.Errorf("the model did not get the text of the command: %s", sent)
	}

	// A command of the workspace takes the name, and its text is sent
	// with the arguments after it when it has no $ARGUMENTS.
	a.publish(map[string]string{"commands/review.md": "Relis avec soin.\n", "commands/Bad.md": "ignorée"})

	if got := names(); got != "workspace:review definition:plan" {
		t.Fatalf("after the command of the workspace: %s", got)
	}

	a.llm.Script(testkit.Reply{Content: "relu avec soin"})

	status, body = start("/review annexe.md")
	if status != http.StatusCreated {
		t.Fatalf("the command of the workspace answered %d %s", status, body)
	}

	mustDecode(t, body, &started)

	if started.Message.Content != "Relis avec soin.\n\nannexe.md" {
		t.Errorf("the text of the command of the workspace: %q", started.Message.Content)
	}

	a.step(started.Turn.ID)

	// An unknown command and a turned off one are refused, nothing sent.
	admin.Form("/admin/definitions/command/disable", url.Values{"key": {"plan"}})

	for _, typed := range []string{"/plan", "/inconnue", "/reset"} {
		var refused testkit.APIError

		status, body := start(typed)
		mustDecode(t, body, &refused)

		if status != http.StatusNotFound || refused.Error.Code != "unknown_command" {
			t.Errorf("%s answered %d %s", typed, status, body)
		}
	}

	if messages := session().Messages; len(messages) != 4 || messages[2].Command != "/review annexe.md" {
		t.Errorf("the stored messages: %+v", messages)
	}
}
