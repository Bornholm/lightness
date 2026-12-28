// Package devserver starts a whole instance on fakes, for a person or a
// browser test to use: a fake identity provider that signs in without asking,
// a fake model provider with scripted behaviour, a local storage, and a
// WebDAV server over HTTPS for personal storage locations.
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
//
// The workspace template "Analyse CSV" and a second model, "Modèle
// d'appoint", are there for the nominal journey and its variants. With
// LIGHTNESS_DEV_CONTROL_FILE, the URL of a control server is written there:
// it changes who the identity provider signs in.
//
// A fake MCP server is declared as "crm", its tools approved: analysts reach
// crm.search and crm.image from the shell, and crm.search and crm.push from
// the agent ("cherche dans le crm", "envoie au crm").
//
// Two more fake MCP servers ask each user for their own credential, for the
// people of the role "connected" only (nora@exemple.fr and
// omar@exemple.fr): "notes" in the user_key mode, which accepts the keys
// notes-demo-1 and notes-demo-2, and "forge" in the oauth_user mode, with a
// fake authorization server that grants every request. The administrator
// holds a key and a linked account for both: "Actualiser" works.
package devserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/bornholm/lightness/internal/adapter/gotenberg"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
	httpserver "github.com/bornholm/lightness/internal/http"
	supervisor "github.com/bornholm/lightness/internal/plugin"
	"github.com/bornholm/lightness/internal/setup"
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
	{"capture de la page", "design_screenshot", map[string]any{"path": "page.html"}},
	{"capture du rapport", "design_screenshot", map[string]any{"path": "rapport.pdf", "page": 1, "width": 600}},
	{"imprime la page", "design_pdf", map[string]any{"path": "page.html", "paper": "A4"}},
	{"texte du pdf", "pdf_read", map[string]any{"path": "doc.pdf"}},
	{"catalogue design", "design_search", map[string]any{"query": "dashboard"}},
	{"brief design", "design_use", map[string]any{"plugin": "dashboard", "brief": "Suivi des ventes", "inputs": map[string]any{"topic": "ventes"}}},
	{"souvenir", "memory_recall", map[string]any{"query": "déploiement en production", "limit": 1}},
	{"pdf", "documents_render_pdf", map[string]any{"markdown": "# Rapport\n\nCe document a été produit par le plugin de démonstration.\n"}},
	{"cherche dans les documents", "library_search", map[string]any{"query": "toiture en ardoise"}},
	{"cherche sur internet", "web_search", map[string]any{"query": "démarches en ligne"}},
	// The address of the local site is known once it runs.
	{"page web", "web_fetch", map[string]any{"url": "{{web}}/demarches"}},
	{"cherche dans le crm", "crm_search", map[string]any{"query": "facture"}},
	{"envoie au crm", "crm_push", map[string]any{"id": "42"}},
}

// respond is a model one can demonstrate with. It looks at the last message:
// a tool result gets a closing sentence, and a few keywords in a user message
// trigger each tool.
func respond(call testkit.LLMCall) testkit.Reply {
	messages, _ := call.Body["messages"].([]any)
	if len(messages) == 0 {
		return testkit.Reply{Content: "Bonjour."}
	}

	if reply, ok := analysis(call, messages); ok {
		return reply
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
	case strings.HasPrefix(lower, "doucement "):
		// A model that thinks two seconds before it does what follows:
		// "doucement lis a.txt".
		inner := maps.Clone(last)
		inner["content"] = content[len("doucement "):]
		body := maps.Clone(call.Body)
		body["messages"] = append(slices.Clone(messages[:len(messages)-1]), inner)
		call.Body = body

		reply := respond(call)
		reply.Stall = 2 * time.Second

		return reply
	case strings.HasPrefix(lower, "écris "):
		path, body, _ := strings.Cut(content[len("écris "):], ":")

		return tool("write_file", map[string]string{"path": strings.TrimSpace(path), "content": strings.TrimSpace(body) + "\n"})
	case strings.HasPrefix(lower, "lis "):
		return tool("read_file", map[string]string{"path": strings.TrimSpace(content[len("lis "):])})
	case strings.HasPrefix(lower, "liste"):
		return tool("list_dir", map[string]string{"path": "."})
	case strings.HasPrefix(lower, "shell:"):
		return tool("shell_exec", map[string]string{"script": strings.TrimSpace(content[len("shell:"):])})
	case strings.HasPrefix(lower, "enchaîne:"):
		// Several scripts in one answer, without a word: "enchaîne: ls ; date".
		// Each ; ends a script, so a script of a scenario holds none.
		var calls []testkit.ReplyToolCall
		for i, script := range strings.Split(content[len("enchaîne:"):], ";") {
			raw, _ := json.Marshal(map[string]string{"script": strings.TrimSpace(script)})
			calls = append(calls, testkit.ReplyToolCall{ID: fmt.Sprintf("call_%d_%d", len(messages), i), Name: "shell_exec", Arguments: string(raw)})
		}
		return testkit.Reply{ToolCalls: calls}
	case strings.HasPrefix(lower, "contexte"):
		// What the extensions added to the instructions of this request.
		first, _ := messages[0].(map[string]any)
		_, added, found := strings.Cut(text(first), "\n# Extension ")
		if !found {
			return testkit.Reply{Content: "Aucune extension n'a ajouté de contexte."}
		}

		return testkit.Reply{Content: "Contexte des extensions :\n\n# Extension " + added}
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
		raw = []byte(strings.ReplaceAll(string(raw), "{{web}}", devWebURL))

		return testkit.Reply{
			Content:   "J'utilise " + demo.tool + ".",
			ToolCalls: []testkit.ReplyToolCall{{ID: fmt.Sprintf("call_%d", len(messages)), Name: demo.tool, Arguments: string(raw)}},
		}
	}

	return testkit.Reply{Content: "Vous avez dit : " + content + "\n\nEssayez « écris notes.md: bonjour », « lis notes.md », « liste », « shell: ls -l », " +
		"ou, avec les extensions, « qcm », « formulaire », « diagramme », « barres », « notation ». " +
		"Avec un CSV produit,catégorie,mois,montant : « analyse ventes.csv », puis « PDF du rapport »."}
}

// text reads the content of a message, a string or a list of parts.
func text(message map[string]any) string {
	switch content := message["content"].(type) {
	case string:
		return content
	case []any:
		var b strings.Builder
		for _, part := range content {
			entry, _ := part.(map[string]any)
			value, _ := entry["text"].(string)
			b.WriteString(value)
		}

		return b.String()
	}

	return ""
}

// result is a tool call of the current request and what came back.
type result struct {
	name, content string
}

// since returns the last user message and the results of the tool calls
// that followed it, in order.
func since(messages []any) (string, []result) {
	start := -1
	for i := len(messages) - 1; i >= 0; i-- {
		message, _ := messages[i].(map[string]any)
		if message["role"] == "user" {
			start = i

			break
		}
	}

	if start < 0 {
		return "", nil
	}

	request, _ := messages[start].(map[string]any)
	names := map[string]string{}
	results := []result{}

	for _, raw := range messages[start+1:] {
		message, _ := raw.(map[string]any)

		switch message["role"] {
		case "assistant":
			calls, _ := message["tool_calls"].([]any)
			for _, rawCall := range calls {
				entry, _ := rawCall.(map[string]any)
				id, _ := entry["id"].(string)
				name, _ := entry["name"].(string)

				if function, ok := entry["function"].(map[string]any); ok {
					name, _ = function["name"].(string)
				}

				names[id] = name
			}
		case "tool":
			id, _ := message["tool_call_id"].(string)
			results = append(results, result{name: names[id], content: text(message)})
		}
	}

	return text(request), results
}

var csvPath = regexp.MustCompile(`[\p{L}\d_./-]+\.csv`)

// groupings are the answers of the question on how to group the amounts,
// with the field of the CSV each one sums by.
var groupings = []struct{ id, label, field, column string }{
	{"categorie", "Par catégorie", "categorie", "Catégorie"},
	{"produit", "Par produit", "produit", "Produit"},
	{"mois", "Par mois", "mois", "Mois"},
}

// analysis plays the analysis of a CSV file of sales, in columns produit,
// catégorie, mois and montant (whole numbers), the way a model would: it
// reads the file, has the shell list the products, asks how to group them,
// has the shell sum the amounts, shows the totals in a diagram and writes
// rapport.md. Each step comes from the results of the previous ones, so what
// it shows is what the shell computed. "PDF du rapport" then reads
// rapport.md and hands its Markdown to the PDF tool.
func analysis(call testkit.LLMCall, messages []any) (testkit.Reply, bool) {
	request, results := since(messages)
	lower := strings.ToLower(request)

	step := func(name string, arguments any) testkit.Reply {
		if !offered(call, name) {
			return testkit.Reply{Content: "L'outil " + name + " n'est pas disponible ici."}
		}

		raw, _ := json.Marshal(arguments)

		return testkit.Reply{
			Content:   "J'utilise " + name + ".",
			ToolCalls: []testkit.ReplyToolCall{{ID: fmt.Sprintf("call_%d", len(messages)), Name: name, Arguments: string(raw)}},
		}
	}

	var last result
	if len(results) > 0 {
		last = results[len(results)-1]
	}

	switch {
	case strings.Contains(lower, "pdf") && strings.Contains(lower, "rapport"):
		switch last.name {
		case "":
			return step("read_file", map[string]string{"path": "rapport.md"}), true
		case "read_file":
			if strings.HasPrefix(last.content, "error:") {
				return testkit.Reply{Content: "Je ne trouve pas rapport.md : demandez d'abord l'analyse."}, true
			}

			return step("documents_render_pdf", map[string]string{"markdown": last.content}), true
		default:
			return testkit.Reply{Content: "Le PDF du rapport est prêt. Vous pouvez l'enregistrer dans le workspace."}, true
		}
	case strings.Contains(lower, "analyse") && csvPath.MatchString(request):
	default:
		return testkit.Reply{}, false
	}

	path := csvPath.FindString(request)
	if strings.HasPrefix(last.content, "error:") || strings.Contains(last.content, "[exit code") && !strings.Contains(last.content, "[exit code 0]") {
		return testkit.Reply{Content: "L'étape " + last.name + " a échoué, j'arrête l'analyse :\n\n" + last.content}, true
	}

	asked := false
	grouping := groupings[0]

	for _, r := range results {
		if r.name != "qcm_ask" {
			continue
		}

		asked = true

		for _, g := range groupings {
			if strings.Contains(r.content, `"`+g.id+`"`) {
				grouping = g
			}
		}
	}

	switch {
	case last.name == "":
		return step("read_file", map[string]string{"path": path}), true
	case last.name == "read_file":
		return step("shell_exec", map[string]string{"script": fmt.Sprintf(
			"echo \"lignes: $(tail -n +2 %[1]s | wc -l)\"\ntail -n +2 %[1]s | cut -d, -f1 | sort -u", path)}), true
	case last.name == "shell_exec" && !asked:
		lines := outputLines(last.content)
		products := []string{}

		for _, line := range lines {
			if !strings.HasPrefix(line, "lignes:") {
				products = append(products, line)
			}
		}

		choices := []map[string]string{}
		for _, g := range groupings {
			choices = append(choices, map[string]string{"id": g.id, "label": g.label})
		}

		return step("qcm_ask", map[string]any{
			"question": fmt.Sprintf("Le fichier compte %d produits (%s). Comment regrouper les montants ?", len(products), strings.Join(products, ", ")),
			"choices":  choices,
		}), true
	case last.name == "qcm_ask":
		if !strings.Contains(last.content, "selected") {
			return testkit.Reply{Content: "Sans réponse sur le regroupement, j'arrête l'analyse."}, true
		}

		return step("shell_exec", map[string]string{"script": fmt.Sprintf(
			"tail -n +2 %s | {\n  declare -A total\n  while IFS=, read -r produit categorie mois montant; do\n"+
				"    total[$%s]=$(( ${total[$%[2]s]:-0} + montant ))\n  done\n"+
				"  for cle in \"${!total[@]}\"; do printf '%%s,%%d\\n' \"$cle\" \"${total[$cle]}\"; done\n} | sort", path, grouping.field)}), true
	case last.name == "shell_exec":
		return step("diagram_show", map[string]any{
			"kind": "bars", "title": "Montant total " + strings.ToLower(grouping.label), "unit": "€", "series": totals(last.content),
		}), true
	case last.name == "diagram_show":
		var aggregation string

		for _, r := range results {
			if r.name == "shell_exec" {
				aggregation = r.content
			}
		}

		var b strings.Builder

		fmt.Fprintf(&b, "# Analyse de %s\n\nMontants additionnés %s.\n\n| %s | Montant total (€) |\n| --- | ---: |\n", path, strings.ToLower(grouping.label), grouping.column)

		sum := 0.0
		for _, entry := range totals(aggregation) {
			fmt.Fprintf(&b, "| %s | %v |\n", entry["label"], entry["value"])
			sum += entry["value"].(float64)
		}

		fmt.Fprintf(&b, "\nTotal : %v €.\n", sum)

		return step("write_file", map[string]string{"path": "rapport.md", "content": b.String()}), true
	case last.name == "write_file":
		return testkit.Reply{Content: "Le rapport est dans rapport.md. Demandez « PDF du rapport » pour en obtenir une version PDF."}, true
	}

	return testkit.Reply{Content: "Analyse terminée."}, true
}

// outputLines returns the lines a shell result printed, without its exit
// code.
func outputLines(content string) []string {
	lines := []string{}

	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "[") {
			lines = append(lines, line)
		}
	}

	return lines
}

// totals reads the "label,total" lines of the aggregation.
func totals(content string) []map[string]any {
	series := []map[string]any{}

	for _, line := range outputLines(content) {
		label, value, ok := strings.Cut(line, ",")
		if number, err := strconv.ParseFloat(value, 64); ok && err == nil {
			series = append(series, map[string]any{"label": label, "value": number})
		}
	}

	return series
}

func TestServe(t *testing.T) {
	if os.Getenv("LIGHTNESS_DEV") == "" {
		t.Skip("set LIGHTNESS_DEV=1 to start the development server")
	}

	plugins := startPlugins(t)

	// A WebDAV server over HTTPS for the personal locations. The guard
	// admits its loopback address, as LIGHTNESS_USER_STORAGE_ALLOWED_HOSTS
	// would, and trusts its certificate.
	dav := testkit.NewWebDAV(t, devWebDAVUser, devWebDAVPassword)

	// A fake MCP server on the loopback address, which the instance admits
	// as LIGHTNESS_MCP_ALLOWED_HOSTS would.
	crm := testkit.NewMCPServer(t)

	var (
		catalog *service.MCP
		renders *service.Renders
	)

	app := testkit.NewApp(t, func(_ *testkit.App, opts *httpserver.Options) {
		if plugins != nil {
			setup.UsePlugins(opts, plugins)
			t.Cleanup(setup.StartJobs(opts.PluginJobs))
		}

		opts.Storages.Network = testkit.LoopbackGuard(dav.TLS())

		// The directory of definitions a browser test fills.
		opts.Definitions.Dir = os.Getenv("LIGHTNESS_DEV_DEFINITIONS_DIR")

		testkit.MCPLoopback(opts.MCP)
		catalog = opts.MCP

		// A renderer that loads nothing: a white picture, and a PDF of
		// one empty page.
		opts.Renders.Renderer = fakeRenderer{}
		opts.Renders.CallbackURL = "http://renderer.invalid"

		// Or a real Gotenberg, which reaches the server by the callback
		// address.
		if address := os.Getenv("LIGHTNESS_DEV_RENDER_URL"); address != "" {
			opts.Renders.Renderer = &gotenberg.Client{URL: address}
			renders = opts.Renders
		}
	})
	// A real Gotenberg reaches the server at its own address.
	if renders != nil {
		renders.CallbackURL = app.Server.URL
	}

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

	// A second model, for the browser test of a model withdrawn by the
	// administrator.
	spare := &model.LLMModel{ProviderID: provider.ID, Name: "appoint", Label: "Modèle d'appoint", ContextWindow: 32000, MaxOutputTokens: 4000, Enabled: true}
	if err := app.Store.SaveModel(ctx, spare); err != nil {
		t.Fatalf("%+v", err)
	}

	// A gateway that lists its own models, for each user with the account
	// they link to it: the role "connected" sees it.
	gateway := testkit.NewLLM(t)
	gateway.Respond = respond
	gateway.Models = func(authorization string) (int, []map[string]any) {
		if !strings.HasPrefix(authorization, "Bearer access-") {
			return http.StatusUnauthorized, nil
		}

		return http.StatusOK, []map[string]any{
			{"id": "equipe/auto", "name": "Modèle découvert", "context_length": 64000, "top_provider": map[string]any{"max_completion_tokens": 8000}},
			{"id": "equipe/rapide"},
		}
	}

	personal := &model.LLMProvider{
		Name: "Passerelle personnelle", Kind: "openai", BaseURL: gateway.BaseURL(), AuthMode: model.AuthUserToken, Enabled: true,
		OAuth:          model.OAuthClient{Issuer: app.IdP.Issuer(), ClientID: "gateway-client", Scopes: []string{"openid"}},
		DiscoverModels: true, DefaultContextWindow: 32000, DefaultMaxOutputTokens: 4000,
	}
	if err := app.Store.SaveProvider(ctx, personal); err != nil {
		t.Fatalf("%+v", err)
	}

	publishTemplate(t, app, m.ID)

	extensions := installExtensions(t, app)

	declareMCP(t, catalog, crm)
	declarePersonalMCP(t, app, catalog)

	app.PublishRules(
		model.AffiliationRule{Kind: model.SelectorEmail, Value: "nora@exemple.fr", Enabled: true, Role: "connected"},
		model.AffiliationRule{Kind: model.SelectorEmail, Value: "omar@exemple.fr", Enabled: true, Role: "connected"},
		model.AffiliationRule{Kind: model.SelectorDomain, Value: "exemple.fr", Enabled: true, Role: "analyst"},
	)

	analyst := model.PolicyDocument{
		Storages:  model.ListRule{Allow: []string{location.ID, model.PersonalStorages}},
		Models:    model.ListRule{Allow: []string{m.ID, spare.ID}},
		Templates: model.ListRule{Allow: []string{model.Wildcard}},
		// The collections a browser test puts in the definitions directory.
		Collections: model.ListRule{Allow: []string{model.Wildcard}},
		Shares:      model.ListRule{Allow: []string{model.Wildcard}},
		Tools:       model.ListRule{Allow: []string{model.Wildcard}},
		// The wildcard does not cover running WebAssembly modules.
		ShellCommands: model.ListRule{Allow: []string{model.Wildcard, model.WasmCommand}},
		Extensions:    model.ListRule{Allow: extensions},
		// The examples of plugins that act outside stay out: the PDF tool
		// only. The fake MCP server shows a tool to confirm.
		ServerToolsAgent: model.ListRule{Allow: []string{"documents.render_pdf", "library.search", "library.read", "web.search", "web.fetch", "crm.search", "crm.push", "render.pdf"}},
		Objects:          map[string]*model.ListRule{"inventory/inventory": {Allow: []string{model.Wildcard}}, "library/collection": {Allow: []string{model.Wildcard, model.PersonalObjects}}},
		ServerToolsShell: model.ListRule{Allow: []string{"library.search", "library.read", "web.search", "web.fetch", "crm.search", "crm.image", "crm.push", "render.pdf"}},
	}
	app.PublishPolicy("analyst", analyst)

	// The role "connected" has the servers that ask for a credential of
	// each user, besides what analysts have.
	connected := analyst
	connected.ServerToolsAgent.Allow = append(slices.Clone(analyst.ServerToolsAgent.Allow), "notes.search", "forge.search")
	connected.ServerToolsShell.Allow = append(slices.Clone(analyst.ServerToolsShell.Allow), "notes.search", "forge.search")
	connected.Models.Allow = append(slices.Clone(analyst.Models.Allow), model.DiscoveredID(personal.ID, model.DiscoveredAll))
	app.PublishPolicy("connected", connected)

	user := os.Getenv("LIGHTNESS_DEV_USER")
	if user == "" {
		user = "alice@exemple.fr"
	}

	app.IdP.SignInAs(testkit.Verified(user))

	fmt.Printf("\nlightness dev server: %s (signs in as %s)\n", app.Server.URL, user)
	fmt.Printf("WebDAV server for personal locations: %s (%s / %s)\n\n", dav.URL, devWebDAVUser, devWebDAVPassword)

	// Before the URL file, which tells that the server is ready.
	if file := os.Getenv("LIGHTNESS_DEV_CONTROL_FILE"); file != "" {
		knowsTheTool(t, app, user)

		if err := os.WriteFile(file, []byte(control(t, app, user, dav)), 0o600); err != nil {
			t.Fatalf("%+v", err)
		}
	}

	if file := os.Getenv("LIGHTNESS_DEV_URL_FILE"); file != "" {
		if err := os.WriteFile(file, []byte(app.Server.URL), 0o600); err != nil {
			t.Fatalf("%+v", err)
		}
	}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
}

// declareMCP declares the fake MCP server as "crm" and approves its tools as
// an administrator would: search and image read, push not classified.
func declareMCP(t *testing.T, catalog *service.MCP, crm *testkit.MCPServer) {
	t.Helper()

	ctx := t.Context()

	server := &model.MCPServer{ID: "crm", Label: "CRM de démonstration", URL: crm.Endpoint, AuthMode: model.MCPAuthNone, Enabled: true}
	if err := catalog.SaveServer(ctx, server, true); err != nil {
		t.Fatalf("%+v", err)
	}

	if err := catalog.Refresh(ctx, nil, "crm"); err != nil {
		t.Fatalf("%+v", err)
	}

	for name, effect := range map[string]string{"search": service.EffectRead, "image": service.EffectRead, "push": ""} {
		tool, err := catalog.Store.GetMCPTool(ctx, "crm", name)
		if err != nil {
			t.Fatalf("%+v", err)
		}

		if err := catalog.ApproveTool(ctx, "crm", name, tool.Fingerprint, effect, nil); err != nil {
			t.Fatalf("%+v", err)
		}
	}
}

// The keys the fake server "notes" accepts.
var devNotesKeys = []string{"notes-demo-1", "notes-demo-2", "notes-demo-admin"}

// declarePersonalMCP declares the fake servers "notes", in the user_key
// mode, and "forge", in the oauth_user mode. The administrator gets a key
// and a linked account first, as "Actualiser" needs them.
func declarePersonalMCP(t *testing.T, app *testkit.App, catalog *service.MCP) {
	t.Helper()

	ctx := t.Context()

	// The administrator, as the identity provider will sign them in.
	user, err := app.Store.UpsertUser(ctx, model.Identity{
		Issuer: app.IdP.Issuer(), Subject: "sub-" + testkit.AdminEmail, Email: testkit.AdminEmail, EmailVerified: true, DisplayName: testkit.AdminEmail,
	}, time.Now())
	if err != nil {
		t.Fatalf("%+v", err)
	}

	admin := &service.Principal{User: user, Role: model.RoleAdmin, CSRFToken: "devserver"}

	notes := testkit.NewMCPServer(t)
	notes.RequireAuthorization(func(header http.Header) bool {
		key, _ := strings.CutPrefix(header.Get("Authorization"), "Bearer ")

		return slices.Contains(devNotesKeys, key)
	})

	server := &model.MCPServer{
		ID: "notes", Label: "Notes personnelles", URL: notes.Endpoint, AuthMode: model.MCPAuthUserKey, Enabled: true,
		KeyHelp: "Clés de démonstration : notes-demo-1 ou notes-demo-2.", KeyURL: "https://notes.exemple.fr/cles",
	}
	if err := catalog.SaveServer(ctx, server, true); err != nil {
		t.Fatalf("%+v", err)
	}

	if _, err := catalog.SetUserKey(ctx, admin, "notes", "notes-demo-admin"); err != nil {
		t.Fatalf("%+v", err)
	}

	approveSearch(t, catalog, admin, "notes")

	forge := testkit.NewMCPServer(t)
	auth := testkit.NewAuthServer(t, "lightness-dev", forge.Endpoint)
	auth.Grant("demo")
	forge.RequireAuthorization(auth.Bearer)

	server = &model.MCPServer{
		ID: "forge", Label: "Forge de démonstration", URL: forge.Endpoint, AuthMode: model.MCPAuthOAuthUser, Enabled: true,
		OAuth: model.OAuthClient{AuthURL: auth.AuthURL(), TokenURL: auth.TokenURL(), ClientID: "lightness-dev", Scopes: []string{"mcp"}},
	}
	if err := catalog.SaveServer(ctx, server, true); err != nil {
		t.Fatalf("%+v", err)
	}

	redirect := app.Server.URL + "/mcp/forge/callback"

	target, err := catalog.BeginAuthorization(ctx, admin, "forge", redirect)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	res, err := client.Get(target)
	if err != nil {
		t.Fatalf("%+v", err)
	}
	res.Body.Close()

	callback, err := url.Parse(res.Header.Get("Location"))
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if _, err := catalog.CompleteAuthorization(ctx, admin, "forge", callback.Query().Get("state"), callback.Query().Get("code"), redirect); err != nil {
		t.Fatalf("%+v", err)
	}

	approveSearch(t, catalog, admin, "forge")
}

// approveSearch lists the tools of a server as the administrator and
// approves search, read.
func approveSearch(t *testing.T, catalog *service.MCP, admin *service.Principal, id string) {
	t.Helper()

	if err := catalog.Refresh(t.Context(), admin, id); err != nil {
		t.Fatalf("%+v", err)
	}

	tool, err := catalog.Store.GetMCPTool(t.Context(), id, "search")
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if err := catalog.ApproveTool(t.Context(), id, "search", tool.Fingerprint, service.EffectRead, nil); err != nil {
		t.Fatalf("%+v", err)
	}
}

// publishTemplate publishes the workspace template "Analyse CSV" of the
// nominal journey: instructions for the agent and a folder for the data.
func publishTemplate(t *testing.T, app *testkit.App, modelID string) {
	t.Helper()

	now := time.Now()
	template := &model.WorkspaceTemplate{
		Key: "analyse-csv", Name: "Analyse CSV", Status: model.StatusPublished, UpdatedAt: now, PublishedAt: &now,
		Spec: model.TemplateSpec{
			Description:  "Analyse de fichiers CSV : agrégations dans le terminal, diagramme et rapport.",
			DefaultModel: modelID,
			Starters: []string{
				"Écris un fichier data/ventes.csv avec dix ventes inventées.",
				"Que contient ce workspace ?",
			},
			Files: []model.TemplateFile{
				{Path: "AGENTS.md", Content: "# Analyse CSV\n\n" +
					"Les fichiers à analyser sont des CSV séparés par des virgules, avec une ligne d'en-tête.\n" +
					"Calcule les agrégations dans le terminal, montre les résultats dans un diagramme, " +
					"puis écris la synthèse dans rapport.md.\n"},
				{Path: "data/LISEZMOI.md", Content: "Déposez ici les fichiers CSV à analyser.\n"},
			},
		},
	}

	if err := app.Store.PublishTemplate(t.Context(), template); err != nil {
		t.Fatalf("%+v", err)
	}

	// The first steps offer it as an example.
	if err := app.Store.SaveInstanceSetting(t.Context(), model.SettingExampleTemplate, template.Key); err != nil {
		t.Fatalf("%+v", err)
	}
}

// knowsTheTool makes an account one that is past its first steps: the
// browser tests use the pages without the tour over them. The accounts whose
// address starts with "nouveau" keep theirs.
func knowsTheTool(t *testing.T, app *testkit.App, address string) {
	t.Helper()

	if strings.HasPrefix(address, "nouveau") {
		return
	}

	account := testkit.Verified(address)

	user, err := app.Store.UpsertUser(t.Context(), model.Identity{
		Issuer: app.IdP.Issuer(), Subject: account.Subject, Email: account.Email, EmailVerified: true, DisplayName: account.Name,
	}, time.Now())
	if err != nil {
		t.Errorf("%+v", err)

		return
	}

	for _, step := range []model.OnboardingStep{model.OnboardingTour, model.OnboardingHidden} {
		if err := app.Store.AddOnboardingStep(t.Context(), user.ID, step, time.Now()); err != nil {
			t.Errorf("%+v", err)
		}
	}
}

// The account of the WebDAV server of the personal locations. It exists only
// in the development server.
const (
	devWebDAVUser     = "demo"
	devWebDAVPassword = "demo-webdav"
)

// control starts what a browser test uses to change who the identity
// provider signs in, for a step done as the administrator, and returns its
// URL. POST /sign-in-as with an address at exemple.fr in the body; an empty
// body comes back to the default user. GET /webdav gives the address and
// the account of the WebDAV server for personal locations.
func control(t *testing.T, app *testkit.App, user string, dav *testkit.WebDAV) string {
	t.Helper()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /webdav", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"url": dav.URL, "username": dav.Username, "password": dav.Password})
	})
	mux.HandleFunc("POST /sign-in-as", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 256))

		address := strings.TrimSpace(string(body))
		if address == "" {
			address = user
		}

		if !strings.HasSuffix(address, "@exemple.fr") {
			http.Error(w, "an address at exemple.fr only", http.StatusBadRequest)

			return
		}

		knowsTheTool(t, app, address)
		app.IdP.SignInAs(testkit.Verified(address))
		w.WriteHeader(http.StatusNoContent)
	})

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	return server.URL
}

// startPlugins runs the plugins built by "make plugins" that are there: the
// PDF plugin, and the web search plugin, on a fake SearXNG instance and a
// small local site unless LIGHTNESS_DEV_SEARXNG_URL names a real instance.
// They are confined when the host allows it, and run without isolation
// otherwise: this server is for development.
func startPlugins(t *testing.T) *supervisor.Supervisor {
	t.Helper()

	descriptors := t.TempDir()

	describe := func(id, extra string) bool {
		binary, err := filepath.Abs(filepath.Join("..", "..", "dist", "plugins", id))
		if err != nil {
			return false
		}

		data, err := os.ReadFile(binary)
		if err != nil {
			return false
		}

		sum := sha256.Sum256(data)
		descriptor := fmt.Sprintf(`{"id": %q, "path": %q, "sha256": %q, "version": "dev"%s}`, id, binary, hex.EncodeToString(sum[:]), extra)

		if err := os.WriteFile(filepath.Join(descriptors, id+".json"), []byte(descriptor), 0o600); err != nil {
			t.Fatalf("%+v", err)
		}

		return true
	}

	found := describe("render-pdf", "")

	searxng, ports := os.Getenv("LIGHTNESS_DEV_SEARXNG_URL"), []string{"80", "443"}
	if searxng == "" {
		searxng = fakeSearXNG(t)
	}

	hosts := []string{`"127.0.0.1"`, `"localhost"`}
	if u, err := url.Parse(searxng); err == nil {
		if u.Port() != "" {
			ports = append(ports, u.Port())
		}
		if host := u.Hostname(); host != "" && host != "127.0.0.1" && host != "localhost" {
			hosts = append(hosts, fmt.Sprintf("%q", host))
		}
	}
	if web := devWeb(t); web != "" {
		_, port, _ := net.SplitHostPort(strings.TrimPrefix(web, "http://"))
		ports = append(ports, port)
	}

	found = describe("web-search", fmt.Sprintf(`, "network": {"ports": [%s], "allowed_hosts": [%s]}, "settings": {"searxng_url": %q, "language": "fr"}`,
		strings.Join(ports, ", "), strings.Join(hosts, ", "), searxng)) || found

	// An example of a plugin with objects and a background job.
	found = describe("inventory", fmt.Sprintf(`, "data_dir": %q`, filepath.Join(t.TempDir(), "inventory"))) || found

	// The collections of documents. LIGHTNESS_DEV_LIBRARY_MODEL names the
	// directory of an embeddings model; without it, they are searched by words.
	readOnly, librarySettings := []string{}, map[string]string{}
	if pdftotext, err := exec.LookPath("pdftotext"); err == nil {
		readOnly, librarySettings["pdftotext"] = append(readOnly, pdftotext), pdftotext
	}
	// LIGHTNESS_DEV_LIBRARY_OCR names the directory of the models of the OCR.
	if dir := os.Getenv("LIGHTNESS_DEV_LIBRARY_OCR"); dir != "" {
		if pdftoppm, err := exec.LookPath("pdftoppm"); err == nil {
			readOnly = append(readOnly, dir, pdftoppm)
			librarySettings["ocr_dir"], librarySettings["pdftoppm"] = dir, pdftoppm
		}
	}
	if dir := os.Getenv("LIGHTNESS_DEV_LIBRARY_MODEL"); dir != "" {
		readOnly, librarySettings["model_dir"] = append(readOnly, dir), dir
	}
	paths, _ := json.Marshal(readOnly)
	values, _ := json.Marshal(librarySettings)
	found = describe("library", fmt.Sprintf(`, "data_dir": %q, "read_only": %s, "settings": %s, "limits": {"memory_bytes": %d, "resident_bytes": %d, "cpu_unlimited": true}`,
		filepath.Join(t.TempDir(), "library"), paths, values, int64(256)<<30, 700<<20)) || found

	if !found {
		return nil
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

// TestAnalysis walks the CSV scenario on made-up results: each step must
// come from the result before it.
func TestAnalysis(t *testing.T) {
	tools := []any{}
	for _, name := range []string{"read_file", "shell_exec", "write_file", "qcm_ask", "diagram_show", "documents_render_pdf"} {
		tools = append(tools, map[string]any{"function": map[string]any{"name": name}})
	}

	messages := []any{map[string]any{"role": "user", "content": "Analyse ventes.csv, s'il te plaît"}}
	next := func(content string) testkit.Reply {
		t.Helper()

		reply, ok := analysis(testkit.LLMCall{Body: map[string]any{"tools": tools}}, messages)
		if !ok {
			t.Fatalf("the scenario did not answer")
		}

		if len(reply.ToolCalls) == 1 {
			call := reply.ToolCalls[0]
			messages = append(messages,
				map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": call.ID, "function": map[string]any{"name": call.Name, "arguments": call.Arguments}}}},
				map[string]any{"role": "tool", "tool_call_id": call.ID, "content": content})
		}

		return reply
	}
	expect := func(reply testkit.Reply, name, fragment string) {
		t.Helper()

		if len(reply.ToolCalls) != 1 || reply.ToolCalls[0].Name != name || !strings.Contains(reply.ToolCalls[0].Arguments, fragment) {
			t.Fatalf("want %s with %q, got %+v", name, fragment, reply)
		}
	}

	expect(next("produit,catégorie,mois,montant\nPommes,Fruits,2026-01,120\n"), "read_file", `"path":"ventes.csv"`)
	expect(next("lignes: 3\nCarottes\nPommes\nPoires\n[exit code 0]"), "shell_exec", "cut -d, -f1")
	expect(next(`{"selected":["mois"]}`), "qcm_ask", "3 produits (Carottes, Pommes, Poires)")
	expect(next("2026-01,245\n2026-02,160\n[exit code 0]"), "shell_exec", "total[$mois]")
	expect(next("shown"), "diagram_show", `{"label":"2026-01","value":245}`)
	expect(next("wrote 120 bytes to rapport.md"), "write_file", `| 2026-02 | 160 |`)

	if reply := next(""); len(reply.ToolCalls) != 0 || !strings.Contains(reply.Content, "rapport.md") {
		t.Fatalf("want the closing sentence, got %+v", reply)
	}

	messages = append(messages, map[string]any{"role": "user", "content": "PDF du rapport"})
	expect(next("# Analyse\n"), "read_file", `"path":"rapport.md"`)
	expect(next("produced"), "documents_render_pdf", `"markdown":"# Analyse\n"`)
}

// fakeRenderer stands in for Gotenberg in the browser tests.
type fakeRenderer struct{}

func (fakeRenderer) Screenshot(_ context.Context, shot port.Screenshot) ([]byte, error) {
	picture := image.NewRGBA(image.Rect(0, 0, shot.Width/10, shot.Height/10))
	draw.Draw(picture, picture.Bounds(), image.White, image.Point{}, draw.Src)

	var out bytes.Buffer
	if err := png.Encode(&out, picture); err != nil {
		return nil, err
	}

	return out.Bytes(), nil
}

func (fakeRenderer) Print(context.Context, port.PrintOptions) ([]byte, error) {
	return []byte("%PDF-1.4\n1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj 2 0 obj<</Type/Pages/Kids[3 0 R]/Count 1>>endobj 3 0 obj<</Type/Page/MediaBox[0 0 595 842]/Parent 2 0 R>>endobj\ntrailer<</Root 1 0 R>>\n%%EOF\n"), nil
}

var (
	devWebOnce sync.Once
	devWebURL  string
)

// devWeb serves the small site the fake search results point to, once per
// process.
func devWeb(t *testing.T) string {
	devWebOnce.Do(func() {
		mux := http.NewServeMux()
		mux.HandleFunc("/demarches", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!doctype html><html><head><title>Les démarches en ligne</title></head><body><nav>Accueil</nav><article>
<h1>Les démarches en ligne</h1>
<p>Une démarche en ligne commence par la création d'un compte. Le formulaire demande ensuite les pièces justificatives, puis le dossier se suit depuis l'espace personnel.</p>
<p>Un conseiller répond par téléphone aux heures d'ouverture. Les délais de traitement vont de quelques jours à quelques semaines selon la démarche.</p>
</article></body></html>`))
		})

		server := httptest.NewServer(mux)
		devWebURL = server.URL
	})

	return devWebURL
}

// fakeSearXNG answers searches in the JSON format of SearXNG, with results
// on the local site.
func fakeSearXNG(t *testing.T) string {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search" || r.URL.Query().Get("format") != "json" {
			http.NotFound(w, r)

			return
		}

		web := devWeb(t)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": []map[string]string{
				{"url": web + "/demarches", "title": "Les démarches en ligne", "content": "Une démarche en ligne commence par la création d'un compte."},
				{"url": "https://www.service-public.gouv.fr/", "title": "Service public", "content": "Le site officiel de l'administration française."},
			},
			"suggestions": []string{r.URL.Query().Get("q") + " pas à pas"},
		})
	}))
	t.Cleanup(server.Close)

	return server.URL
}
