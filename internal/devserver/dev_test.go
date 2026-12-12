// Package devserver starts a whole instance on fakes, for a person or a
// browser test to use: a fake identity provider that signs in without asking,
// a fake model provider with scripted behaviour, and a local storage.
//
//	LIGHTNESS_DEV=1 go test ./internal/devserver -run TestServe -timeout 0 -v
//
// The URL is printed, and written to the file LIGHTNESS_DEV_URL_FILE names.
// LIGHTNESS_DEV_USER chooses who the identity provider signs in: an address
// at exemple.fr is an analyst, root@exemple.fr the administrator.
//
// The Web extensions built by "make extensions" into dist/extensions are
// installed, approved and allowed to analysts. With
// LIGHTNESS_DEV_TEST_EXTENSIONS=1, those of dist/test-extensions too: the
// browser tests use them.
package devserver

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	pluginadapter "github.com/bornholm/lightness/internal/adapter/plugin"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/service"
	httpserver "github.com/bornholm/lightness/internal/http"
	supervisor "github.com/bornholm/lightness/internal/plugin"
	"github.com/bornholm/lightness/internal/testkit"
)

// offered tells whether the model was told about a tool.
func offered(call testkit.LLMCall, name string) bool {
	tools, _ := call.Body["tools"].([]any)
	for _, tool := range tools {
		entry, _ := tool.(map[string]any)
		function, _ := entry["function"].(map[string]any)
		if function["name"] == name {
			return true
		}
	}

	return false
}

// demos are the calls a keyword of a user message triggers, for the tools
// of the Web extensions and of the server plugins.
var demos = []struct {
	keyword, tool string
	arguments     any
}{
	{"qcm", "qcm_ask", map[string]any{
		"question": "Quel format préférez-vous pour le rapport ?",
		"choices": []map[string]string{
			{"id": "pdf", "label": "PDF"}, {"id": "md", "label": "Markdown"}, {"id": "html", "label": "Page HTML"},
		},
	}},
	{"formulaire", "form_ask", map[string]any{
		"title":       "Inscription à l'atelier",
		"description": "Ces informations servent à préparer l'atelier.",
		"schema": map[string]any{
			"type":     "object",
			"required": []string{"nom", "age"},
			"properties": map[string]any{
				"nom":        map[string]any{"type": "string", "title": "Nom", "minLength": 1},
				"age":        map[string]any{"type": "integer", "title": "Âge", "minimum": 18, "description": "18 ans au moins."},
				"niveau":     map[string]any{"type": "string", "title": "Niveau", "enum": []string{"débutant", "confirmé", "expert"}},
				"newsletter": map[string]any{"type": "boolean", "title": "Recevoir la lettre d'information"},
			},
		},
	}},
	{"barres", "diagram_show", map[string]any{
		"kind": "bars", "title": "Fichiers par dossier", "unit": "fichiers",
		"series": []map[string]any{{"label": "docs", "value": 12}, {"label": "src", "value": 30}, {"label": "tests", "value": 7}},
	}},
	{"diagramme", "diagram_show", map[string]any{
		"kind": "graph", "title": "Circuit de validation",
		"nodes": []map[string]string{{"id": "a", "label": "Rédaction"}, {"id": "b", "label": "Relecture"}, {"id": "c", "label": "Publication"}},
		"edges": []map[string]string{{"from": "a", "to": "b", "label": "soumet"}, {"from": "b", "to": "c", "label": "valide"}, {"from": "b", "to": "a", "label": "corrige"}},
	}},
	{"notation", "rating_ask", map[string]any{"question": "Ce résumé vous convient-il ?", "low": "Pas du tout", "high": "Tout à fait"}},
	{"sonde", "probe_check", map[string]any{}},
	{"pdf", "documents_render_pdf", map[string]any{"markdown": "# Rapport\n\nCe document a été produit par le plugin de démonstration.\n"}},
}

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

	// "écris a.txt: contenu", "lis a.txt", "liste", "shell: commande", then
	// the keywords of the demos.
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
	}

	lower := strings.ToLower(content)
	for _, demo := range demos {
		if !strings.Contains(lower, demo.keyword) {
			continue
		}

		if !offered(call, demo.tool) {
			return testkit.Reply{Content: "L'outil " + demo.tool + " n'est pas disponible ici."}
		}

		raw, _ := json.Marshal(demo.arguments)

		return testkit.Reply{
			Content:   "J'utilise " + demo.tool + ".",
			ToolCalls: []testkit.ReplyToolCall{{ID: fmt.Sprintf("call_%d", len(messages)), Name: demo.tool, Arguments: string(raw)}},
		}
	}

	return testkit.Reply{Content: "Vous avez dit : " + content + "\n\nEssayez « écris notes.md: bonjour », « lis notes.md », « liste », « shell: ls -l », " +
		"ou, avec les extensions, « qcm », « formulaire », « diagramme », « barres », « notation »."}
}

func TestServe(t *testing.T) {
	if os.Getenv("LIGHTNESS_DEV") == "" {
		t.Skip("set LIGHTNESS_DEV=1 to start the development server")
	}

	plugins := startPlugins(t)

	app := testkit.NewApp(t, func(_ *testkit.App, opts *httpserver.Options) {
		if plugins != nil {
			opts.Conversations.Remote = &pluginadapter.Remote{Supervisor: plugins}
		}
	})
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

	extensions := installExtensions(t, app)

	app.PublishRules(model.AffiliationRule{Kind: model.SelectorDomain, Value: "exemple.fr", Enabled: true, Role: "analyst"})
	app.PublishPolicy("analyst", model.PolicyDocument{
		Storages:      model.ListRule{Allow: []string{location.ID}},
		Models:        model.ListRule{Allow: []string{m.ID}},
		Templates:     model.ListRule{Allow: []string{model.Wildcard}},
		Tools:         model.ListRule{Allow: []string{model.Wildcard}},
		ShellCommands: model.ListRule{Allow: []string{model.Wildcard}},
		Extensions:    model.ListRule{Allow: extensions},
		// The examples that act outside stay out: the PDF tool only.
		ServerToolsAgent: model.ListRule{Allow: []string{"documents.render_pdf"}},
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

// startPlugins runs the PDF plugin built by "make plugins", if it is there.
// It is confined when the host allows it, and runs without isolation
// otherwise: this server is for development.
func startPlugins(t *testing.T) *supervisor.Supervisor {
	t.Helper()

	binary, err := filepath.Abs(filepath.Join("..", "..", "dist", "plugins", "render-pdf"))
	if err != nil {
		return nil
	}

	data, err := os.ReadFile(binary)
	if err != nil {
		return nil
	}

	sum := sha256.Sum256(data)
	descriptors := t.TempDir()
	descriptor := fmt.Sprintf(`{"id": "render-pdf", "path": %q, "sha256": %q, "version": "dev"}`, binary, hex.EncodeToString(sum[:]))

	if err := os.WriteFile(filepath.Join(descriptors, "render-pdf.json"), []byte(descriptor), 0o600); err != nil {
		t.Fatalf("%+v", err)
	}

	// The socket of a plugin needs a short path.
	short, err := os.MkdirTemp("", "p")
	if err != nil {
		t.Fatalf("%+v", err)
	}

	t.Cleanup(func() { _ = os.RemoveAll(short) })

	for _, insecure := range []bool{false, true} {
		plugins := supervisor.New(supervisor.Options{Dir: descriptors, TempDir: short, InsecureDev: insecure})
		if err := plugins.Start(t.Context()); err != nil {
			t.Fatalf("%+v", err)
		}

		if len(plugins.Tools()) > 0 {
			t.Cleanup(func() { _ = plugins.Close() })

			return plugins
		}

		for _, status := range plugins.Plugins() {
			t.Logf("plugin %s is %s (insecure=%v): %s", status.ID, status.State, insecure, status.Reason)
		}

		_ = plugins.Close()
	}

	return nil
}

// installExtensions installs and approves the packages built by "make
// extensions", and returns their identifiers.
func installExtensions(t *testing.T, app *testkit.App) []string {
	t.Helper()

	patterns := []string{filepath.Join("..", "..", "dist", "extensions", "*.zip")}
	if os.Getenv("LIGHTNESS_DEV_TEST_EXTENSIONS") != "" {
		patterns = append(patterns, filepath.Join("..", "..", "dist", "test-extensions", "*.zip"))
	}

	extensions := &service.Extensions{Store: app.Store}
	ids := []string{}

	for _, pattern := range patterns {
		archives, _ := filepath.Glob(pattern)

		for _, archive := range archives {
			data, err := os.ReadFile(archive)
			if err != nil {
				t.Fatalf("%+v", err)
			}

			extension, err := extensions.Install(t.Context(), data)
			if err != nil {
				t.Fatalf("%s: %+v", archive, err)
			}

			if err := extensions.Approve(t.Context(), extension.ID); err != nil {
				t.Fatalf("%+v", err)
			}

			ids = append(ids, extension.ID)
			fmt.Printf("extension %s %s installed from %s\n", extension.ID, extension.Version, archive)
		}
	}

	return ids
}
