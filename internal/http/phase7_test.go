package http_test

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
	httpserver "github.com/bornholm/lightness/internal/http"
	"github.com/bornholm/lightness/internal/testkit"
)

const (
	previewCSP   = "sandbox allow-scripts; default-src 'self' 'unsafe-inline' data: blob:; connect-src 'none'; form-action 'none'"
	extensionCSP = "sandbox allow-scripts; default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; " +
		"font-src 'self' data:; connect-src 'none'; form-action 'none'; base-uri 'none'; frame-ancestors 'self'"
)

func htmlManifest(capabilities ...string) map[string]any {
	return map[string]any{
		"id": "html", "name": "Pages HTML", "version": "1.0.0", "sdk": "1", "entry": "index.html",
		"capabilities": capabilities,
		"contributions": map[string]any{
			"viewers": []any{map[string]any{"id": "page", "title": "Page", "suffixes": []string{".html", ".htm"}}},
		},
	}
}

// allowExtensions publishes the policy of the analysts with these
// extensions.
func (a *agentApp) allowExtensions(ids ...string) {
	a.PublishPolicy("analyst", model.PolicyDocument{
		Storages:      model.ListRule{Allow: []string{a.storage.ID}},
		Models:        model.ListRule{Allow: []string{a.modelID}},
		Tools:         model.ListRule{Allow: allTools},
		ShellCommands: model.ListRule{Allow: []string{model.Wildcard}},
		Extensions:    model.ListRule{Allow: ids},
	})
}

// publishAs commits files in a workspace as the human of a client.
func publishAs(t *testing.T, client *testkit.Client, ws string, files map[string]string) {
	t.Helper()

	held := lease(t, client, ws, "tab", true)
	batch := model.Batch{OperationID: fmt.Sprintf("op-%d", time.Now().UnixNano()), BaseRevision: held.Revision, LeaseEpoch: held.Epoch}

	for path, content := range files {
		putBlob(t, client, ws, content)
		batch.Upserts = append(batch.Upserts, model.Upsert{Path: path, SHA256: sha(content), Size: int64(len(content)), Origin: model.OriginHuman})
	}

	if status, body := client.Raw(http.MethodPost, "/api/workspaces/"+ws+"/commits", batch); status != http.StatusOK {
		t.Fatalf("commit answered %d: %s", status, body)
	}
}

type previewOut struct {
	Token     string `json:"token"`
	Base      string `json:"base"`
	ExpiresAt string `json:"expires_at"`
}

func askPreview(t *testing.T, client *testkit.Client, ws string) (int, previewOut) {
	t.Helper()

	var out previewOut

	status := client.JSON(http.MethodPost, "/api/workspaces/"+ws+"/preview", nil, &out)

	return status, out
}

type fetched struct {
	status int
	header http.Header
	body   string
}

// anonymous fetches a path without cookie, as the frame of a preview does.
func anonymous(t *testing.T, app *testkit.App, path string) fetched {
	t.Helper()

	res, err := http.Get(app.Server.URL + path)
	if err != nil {
		t.Fatalf("%+v", err)
	}
	defer res.Body.Close()

	body, _ := io.ReadAll(res.Body)

	return fetched{status: res.StatusCode, header: res.Header, body: string(body)}
}

func checkPreviewHeaders(t *testing.T, what string, got fetched) {
	t.Helper()

	for name, want := range map[string]string{
		"Content-Security-Policy": previewCSP, "X-Content-Type-Options": "nosniff", "Cache-Control": "no-store", "Referrer-Policy": "no-referrer",
	} {
		if value := got.header.Get(name); value != want {
			t.Errorf("%s: %s is %q", what, name, value)
		}
	}
}

// X-03: the preview serves the published files of one workspace to the
// holder of a token, under its own policy, and nothing else to anyone.
func TestX03_PreviewIsolation(t *testing.T) {
	clock := &struct{ now time.Time }{now: time.Now()}

	a := newAgentApp(t, 64000, func(opts *httpserver.Options) {
		opts.Previews.Now = func() time.Time { return clock.now }
	})
	a.install(pack(t, htmlManifest("viewers", "preview", "files.read"), nil))

	publishAs(t, a.client, a.ws, map[string]string{
		"index.html": "<!doctype html><link rel=stylesheet href=style.css><h1>Site</h1>", "style.css": "h1{color:red}",
		"img/logo.svg": "<svg xmlns='http://www.w3.org/2000/svg'/>", "docs/index.html": "<h1>Docs</h1>", "notes.htm": "<p>notes</p>",
	})

	bob := a.Login(testkit.Verified("bob@exemple.fr"))
	theirs := createWorkspace(t, bob, a.storage.ID, "Secret")
	publishAs(t, bob, theirs, map[string]string{"secret.html": "secret de bob"})

	// The token goes through the session and its CSRF token.
	if status, _ := a.NewClient().Raw(http.MethodPost, "/api/workspaces/"+a.ws+"/preview", nil); status != http.StatusUnauthorized {
		t.Errorf("a preview without session answered %d", status)
	}

	csrfless := *a.client
	csrfless.CSRF = ""

	if status, _ := csrfless.Raw(http.MethodPost, "/api/workspaces/"+a.ws+"/preview", nil); status != http.StatusForbidden {
		t.Errorf("a preview without CSRF token answered %d", status)
	}

	if status, _ := askPreview(t, bob, a.ws); status != http.StatusNotFound {
		t.Errorf("bob asked a preview of the workspace of alice: %d", status)
	}

	status, grant := askPreview(t, a.client, a.ws)
	if status != http.StatusCreated || grant.Base != "/preview/"+grant.Token+"/" || len(grant.Token) != 43 || grant.ExpiresAt == "" {
		t.Fatalf("the preview answered %d %+v", status, grant)
	}

	types := map[string]string{
		"": "text/html; charset=utf-8", "index.html": "text/html; charset=utf-8", "style.css": "text/css; charset=utf-8",
		"img/logo.svg": "image/svg+xml", "docs/": "text/html; charset=utf-8", "notes.htm": "text/html; charset=utf-8",
	}

	for path, contentType := range types {
		got := anonymous(t, a.App, grant.Base+path)
		if got.status != http.StatusOK || got.header.Get("Content-Type") != contentType {
			t.Errorf("%q answered %d %q", path, got.status, got.header.Get("Content-Type"))
		}

		checkPreviewHeaders(t, path, got)
	}

	if got := anonymous(t, a.App, grant.Base+"docs/"); got.body != "<h1>Docs</h1>" {
		t.Errorf("a directory serves %q", got.body)
	}

	notFound := anonymous(t, a.App, "/preview/inconnu/index.html")
	if notFound.status != http.StatusNotFound {
		t.Fatalf("an unknown token answered %d", notFound.status)
	}

	checkPreviewHeaders(t, "unknown token", notFound)

	if got := anonymous(t, a.App, "/preview/"); got.status != http.StatusNotFound {
		t.Errorf("/preview/ answered %d", got.status)
	} else {
		checkPreviewHeaders(t, "/preview/", got)
	}

	refused := func(what, path string) {
		t.Helper()

		got := anonymous(t, a.App, path)
		if got.status != http.StatusNotFound || got.body != notFound.body || strings.Contains(got.body, "secret") {
			t.Errorf("%s: answered %d %q", what, got.status, got.body)
		}
	}

	// Paths that leave the workspace, or name what is not a published file.
	for _, path := range []string{
		"../" + theirs + "/secret.html", "%2e%2e/" + theirs + "/secret.html", "%2E%2E%2F" + theirs + "%2Fsecret.html",
		"..%2fsecret.html", "/etc/passwd", "%2fetc%2fpasswd", "secret.html", "docs", "absent.html", "img/..%2f..%2fsecret.html",
	} {
		refused("path "+path, grant.Base+path)
	}

	// The token of bob opens the files of bob only.
	_, other := askPreview(t, bob, theirs)
	refused("the token of bob on the files of alice", other.Base+"index.html")

	if got := anonymous(t, a.App, other.Base+"secret.html"); got.status != http.StatusOK {
		t.Errorf("bob could not preview his own files: %d", got.status)
	}

	// The role loses the storage of the workspace after the token was given.
	a.PublishPolicy("analyst", model.PolicyDocument{
		Models: model.ListRule{Allow: []string{a.modelID}}, Extensions: model.ListRule{Allow: []string{"html"}},
	})
	refused("lost rights", grant.Base+"index.html")

	// Back, then the token expires.
	a.allowExtensions("html")

	if got := anonymous(t, a.App, grant.Base+"index.html"); got.status != http.StatusOK {
		t.Fatalf("the token should work again with the rights: %d", got.status)
	}

	clock.now = clock.now.Add(time.Hour)
	refused("expired token", grant.Base+"index.html")
}

// X-05: without the capability preview, no address is given.
func TestX05_PreviewNeedsTheCapability(t *testing.T) {
	a := newAgentApp(t, 64000)
	a.install(pack(t, htmlManifest("viewers", "files.read"), nil))

	status, raw := a.client.Raw(http.MethodPost, "/api/workspaces/"+a.ws+"/preview", nil)
	if status != http.StatusForbidden || strings.Contains(string(raw), "token") {
		t.Errorf("a preview without the capability answered %d %s", status, raw)
	}
}

// The files of an extension with the capability preview may frame the
// instance, and only those.
func TestExtensionCSP_FrameSrcForPreview(t *testing.T) {
	a := newAgentApp(t, 64000)

	with := a.install(pack(t, htmlManifest("viewers", "preview"), nil))
	without := a.install(pack(t, quizManifest("1.0.0", "interactions"), nil))

	for _, c := range []struct {
		extension *model.Extension
		want      string
	}{
		{with, extensionCSP + "; frame-src 'self'"},
		{without, extensionCSP},
	} {
		for _, name := range []string{"index.html", "main.js"} {
			got := anonymous(t, a.App, "/ext/"+c.extension.ID+"/"+c.extension.SHA256+"/"+name)
			if got.status != http.StatusOK || got.header.Get("Content-Security-Policy") != c.want {
				t.Errorf("%s/%s answered %d with %q", c.extension.ID, name, got.status, got.header.Get("Content-Security-Policy"))
			}
		}
	}
}

func memoryManifest(capabilities ...string) map[string]any {
	return map[string]any{
		"id": "memory", "name": "Mémoire", "version": "1.0.0", "sdk": "1", "entry": "index.html",
		"capabilities": capabilities,
		"contributions": map[string]any{
			"instructions":  "Consulte la mémoire avant de répondre.",
			"context_files": []string{"MEMORY.md", "memory/absent.md", "big.md"},
		},
	}
}

func (a *agentApp) systemPromptOfATurn() string {
	a.T.Helper()

	before := len(a.llm.Calls())
	a.llm.Script(testkit.Reply{Content: "ok"})

	turn := a.start("Bonjour")
	if step := a.step(turn); step.Status != http.StatusOK || step.Turn.Status != "done" {
		a.T.Fatalf("the turn answered %d %s", step.Status, step.Raw)
	}

	system, _ := a.sent(before)[0]["content"].(string)

	return system
}

// X-04: the context files of an active extension reach the model after
// AGENTS.md, bounded, and only for the people who run the extension.
func TestX04_ExtensionContextInThePrompt(t *testing.T) {
	a := newAgentApp(t, 64000)
	a.install(pack(t, memoryManifest("context", "files.read"), nil))

	a.publish(map[string]string{
		"AGENTS.md": "Consignes du workspace.",
		"MEMORY.md": "- Le client préfère les rapports en PDF.",
		"big.md":    strings.Repeat("x", 20<<10) + "FIN",
	})

	system := a.systemPromptOfATurn()

	for _, want := range []string{
		"# Extension memory (Mémoire)", "no tool and no permission", "Consulte la mémoire avant de répondre.",
		"## File MEMORY.md, loaded by the extension memory", "Le client préfère les rapports en PDF.",
		"## File big.md", "[cut here",
		"## File memory/absent.md, declared by the extension memory\n\n(This file does not exist",
	} {
		if !strings.Contains(system, want) {
			t.Errorf("the system prompt lacks %q", want)
		}
	}

	if strings.Count(system, "(This file does not exist") != 1 || strings.Contains(system, "FIN") {
		t.Error("the system prompt calls a file missing that is not, or holds a file beyond its bound")
	}

	if strings.Index(system, "Consignes du workspace.") > strings.Index(system, "# Extension memory") {
		t.Error("the extension comes before AGENTS.md")
	}

	// The role no longer runs the extension: nothing of it is sent.
	a.allowExtensions()

	if system := a.systemPromptOfATurn(); strings.Contains(system, "rapports en PDF") || strings.Contains(system, "Consulte la mémoire") {
		t.Error("the context of an extension that is not active was sent")
	}
}

// A directory exists, made by hand or by the files it holds: the agent must
// not hear the contrary.
func TestPrompt_ContextFileIsADirectory(t *testing.T) {
	a := newAgentApp(t, 64000)
	manifest := memoryManifest("context", "files.read")
	manifest["contributions"].(map[string]any)["context_files"] = []string{"made", "implied"}
	a.install(pack(t, manifest, nil))
	a.publish(map[string]string{"made/": "", "implied/note.md": "Bonjour"})

	if system := a.systemPromptOfATurn(); !strings.Contains(system, "# Extension memory") || strings.Contains(system, "## File") {
		t.Error("the system prompt speaks of a directory as of a file")
	}
}

// An empty workspace is said to be so, until it holds something.
func TestPrompt_EmptyWorkspace(t *testing.T) {
	a := newAgentApp(t, 64000)
	const empty = "holds no file"

	if system := a.systemPromptOfATurn(); !strings.Contains(system, empty) {
		t.Error("the agent does not know that the workspace is empty")
	}

	a.publish(map[string]string{"notes.md": "Bonjour"})
	if system := a.systemPromptOfATurn(); strings.Contains(system, empty) {
		t.Error("the agent hears that a workspace with a file is empty")
	}
}

// The administration shows the new capabilities and contributions.
func TestAdminShowsViewersAndContext(t *testing.T) {
	a := newAgentApp(t, 64000)
	a.install(pack(t, memoryManifest("context"), nil))
	a.install(pack(t, htmlManifest("viewers", "preview"), nil))

	admin := a.Login(testkit.Verified(testkit.AdminEmail))

	status, page := admin.Raw(http.MethodGet, "/admin/extensions", nil)
	if status != http.StatusOK {
		t.Fatalf("the page answered %d", status)
	}

	for _, want := range []string{
		"Afficher des fichiers dans l&#39;éditeur", "Servir un aperçu des fichiers publiés du workspace", "Ajouter du texte et des fichiers aux instructions de l&#39;agent",
		"Afficheur de fichiers : Page (.html, .htm)", "MEMORY.md, memory/absent.md, big.md", "Consulte la mémoire avant de répondre.",
	} {
		if !strings.Contains(string(page), want) {
			t.Errorf("the page lacks %q", want)
		}
	}
}
