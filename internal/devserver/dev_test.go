// Package devserver starts a whole instance on fakes, for a person or a
// browser test to use: a fake identity provider that signs in without asking,
// a fake model provider with scripted behaviour, and a local storage.
//
//	LIGHTNESS_DEV=1 go test ./internal/devserver -run TestServe -timeout 0 -v
//
// The URL is printed, and written to the file LIGHTNESS_DEV_URL_FILE names.
// LIGHTNESS_DEV_USER chooses who the identity provider signs in: an address
// at exemple.fr is an analyst, root@exemple.fr the administrator.
package devserver

import (
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"testing"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/testkit"
)

// respond is a model one can demonstrate with. It looks at the last message:
// a tool result gets a closing sentence, and a few keywords in a user message
// trigger each tool.
func respond(call testkit.LLMCall) testkit.Reply {
	messages, _ := call.Body["messages"].([]any)
	if len(messages) == 0 {
		return testkit.Reply{Content: "Bonjour."}
	}

	last, _ := messages[len(messages)-1].(map[string]any)
	role, _ := last["role"].(string)
	content, _ := last["content"].(string)

	if role == "tool" {
		return testkit.Reply{Content: "Résultat de l'outil :\n\n" + content}
	}

	tool := func(name string, args map[string]string) testkit.Reply {
		raw, _ := json.Marshal(args)

		return testkit.Reply{
			Content:   "J'utilise " + name + ".",
			ToolCalls: []testkit.ReplyToolCall{{ID: fmt.Sprintf("call_%d", len(messages)), Name: name, Arguments: string(raw)}},
		}
	}

	// "écris a.txt: contenu", "lis a.txt", "liste", "shell: commande".
	switch lower := strings.ToLower(content); {
	case strings.HasPrefix(lower, "écris "):
		path, body, _ := strings.Cut(content[len("écris "):], ":")

		return tool("write_file", map[string]string{"path": strings.TrimSpace(path), "content": strings.TrimSpace(body) + "\n"})
	case strings.HasPrefix(lower, "lis "):
		return tool("read_file", map[string]string{"path": strings.TrimSpace(content[len("lis "):])})
	case strings.HasPrefix(lower, "liste"):
		return tool("list_dir", map[string]string{"path": "."})
	case strings.HasPrefix(lower, "shell:"):
		return tool("shell_exec", map[string]string{"script": strings.TrimSpace(content[len("shell:"):])})
	case strings.HasPrefix(lower, "skill "):
		return tool("load_skill", map[string]string{"id": strings.TrimSpace(content[len("skill "):])})
	default:
		return testkit.Reply{Content: "Vous avez dit : " + content + "\n\nEssayez « écris notes.md: bonjour », « lis notes.md », « liste » ou « shell: ls -l »."}
	}
}

func TestServe(t *testing.T) {
	if os.Getenv("LIGHTNESS_DEV") == "" {
		t.Skip("set LIGHTNESS_DEV=1 to start the development server")
	}

	app := testkit.NewApp(t)
	fake := testkit.NewLLM(t)
	fake.Respond = respond

	t.Setenv("LIGHTNESS_DEV_LLM_KEY", "dev-key")

	ctx := t.Context()

	location := &model.StorageLocation{Name: "Disque local", Kind: "local-server", Config: map[string]string{"root": t.TempDir()}, Enabled: true}
	if err := app.Store.SaveStorage(ctx, location); err != nil {
		t.Fatalf("%+v", err)
	}

	provider := &model.LLMProvider{
		Name: "Fournisseur de démonstration", Kind: "openai", BaseURL: fake.BaseURL(),
		AuthMode: model.AuthAPIKey, SecretRef: "env:LIGHTNESS_DEV_LLM_KEY", Enabled: true,
	}
	if err := app.Store.SaveProvider(ctx, provider); err != nil {
		t.Fatalf("%+v", err)
	}

	m := &model.LLMModel{ProviderID: provider.ID, Name: "demo", Label: "Modèle de démonstration", ContextWindow: 32000, MaxOutputTokens: 4000, Enabled: true}
	if err := app.Store.SaveModel(ctx, m); err != nil {
		t.Fatalf("%+v", err)
	}

	app.PublishRules(model.AffiliationRule{Kind: model.SelectorDomain, Value: "exemple.fr", Enabled: true, Role: "analyst"})
	app.PublishPolicy("analyst", model.PolicyDocument{
		Storages:      model.ListRule{Allow: []string{location.ID}},
		Models:        model.ListRule{Allow: []string{m.ID}},
		Templates:     model.ListRule{Allow: []string{model.Wildcard}},
		Tools:         model.ListRule{Allow: []string{model.Wildcard}},
		ShellCommands: model.ListRule{Allow: []string{model.Wildcard}},
	})

	user := os.Getenv("LIGHTNESS_DEV_USER")
	if user == "" {
		user = "alice@exemple.fr"
	}

	app.IdP.SignInAs(testkit.Verified(user))

	fmt.Printf("\nlightness dev server: %s (signs in as %s)\n\n", app.Server.URL, user)

	if file := os.Getenv("LIGHTNESS_DEV_URL_FILE"); file != "" {
		if err := os.WriteFile(file, []byte(app.Server.URL), 0o600); err != nil {
			t.Fatalf("%+v", err)
		}
	}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
}
