package http_test

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bornholm/lightness/internal/adapter/gotenberg"
	"github.com/bornholm/lightness/internal/core/service"
	httpserver "github.com/bornholm/lightness/internal/http"
	"github.com/bornholm/lightness/internal/testkit"
)

// fakeGotenberg loads the address it is given, like the Chromium of
// Gotenberg, and answers with what it read.
type fakeGotenberg struct {
	server *httptest.Server
	// hold, when set, keeps the renderings of a page named "slow" until
	// it is closed.
	hold chan struct{}

	mu    sync.Mutex
	forms []map[string]string
}

func newFakeGotenberg(t *testing.T) *fakeGotenberg {
	f := &fakeGotenberg{}

	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		reader := multipart.NewReader(r.Body, params["boundary"])
		form := map[string]string{"route": r.URL.Path}

		for {
			part, err := reader.NextPart()
			if err != nil {
				break
			}

			value, _ := io.ReadAll(part)
			form[part.FormName()] = string(value)
		}

		f.mu.Lock()
		f.forms = append(f.forms, form)
		f.mu.Unlock()

		if strings.Contains(form["url"], "slow") && f.hold != nil {
			<-f.hold
		}

		if strings.Contains(form["url"], "broken") {
			http.Error(w, "the page failed to load: "+form["url"], http.StatusBadRequest)

			return
		}

		res, err := http.Get(form["url"])
		if err != nil {
			http.Error(w, "unreachable", http.StatusBadRequest)

			return
		}
		defer res.Body.Close()

		page, _ := io.ReadAll(res.Body)

		f.mu.Lock()
		form["csp"] = res.Header.Get("Content-Security-Policy")
		f.mu.Unlock()

		if res.StatusCode != http.StatusOK {
			http.Error(w, "the page answered "+res.Status+" for "+form["url"], http.StatusBadRequest)

			return
		}

		if strings.HasSuffix(r.URL.Path, "/screenshot/url") {
			_, _ = w.Write(append([]byte("\x89PNG "), page...))
		} else {
			_, _ = w.Write(append([]byte("%PDF "), page...))
		}
	}))
	t.Cleanup(f.server.Close)

	return f
}

func (f *fakeGotenberg) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return len(f.forms)
}

func (f *fakeGotenberg) last() map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.forms[len(f.forms)-1]
}

func newRenderApp(t *testing.T, capabilities ...string) (*agentApp, *fakeGotenberg) {
	fake := newFakeGotenberg(t)

	var renders *service.Renders

	a := newAgentApp(t, 64000, func(opts *httpserver.Options) {
		renders = opts.Renders
		renders.Renderer = &gotenberg.Client{URL: fake.server.URL}
	})
	renders.CallbackURL = a.Server.URL

	a.install(pack(t, htmlManifest(append([]string{"viewers"}, capabilities...)...), nil))

	return a, fake
}

func (a *agentApp) render(req map[string]any) (int, http.Header, []byte) {
	a.T.Helper()

	data, _ := json.Marshal(req)
	res := a.client.Do(http.MethodPost, "/api/workspaces/"+a.ws+"/render", "application/json", bytes.NewReader(data))
	defer res.Body.Close()

	body, _ := io.ReadAll(res.Body)

	return res.StatusCode, res.Header, body
}

// The server has the renderer load the published page by an address of
// the preview, with a token it revokes once the rendering ends.
func TestRender(t *testing.T) {
	a, fake := newRenderApp(t, "render")

	publishAs(t, a.client, a.ws, map[string]string{"site/index page.html": "<h1>Accueil</h1>", "notes.txt": "texte"})

	status, header, body := a.render(map[string]any{"kind": "screenshot", "path": "site/index page.html", "width": 640, "full_page": true})
	if status != http.StatusOK || header.Get("Content-Type") != "image/png" || string(body) != "\x89PNG <h1>Accueil</h1>" {
		t.Fatalf("the screenshot answered %d %q %q", status, header.Get("Content-Type"), body)
	}

	form := fake.last()
	if form["route"] != "/forms/chromium/screenshot/url" || form["width"] != "640" || form["height"] != "800" || form["clip"] != "" ||
		!strings.HasPrefix(form["url"], a.Server.URL+"/preview/") || !strings.HasSuffix(form["url"], "/site/index%20page.html") {
		t.Errorf("the renderer was asked %+v", form)
	}

	// The token served this rendering only.
	if got := anonymous(t, a.App, strings.TrimPrefix(form["url"], a.Server.URL)); got.status != http.StatusNotFound {
		t.Errorf("the token of a rendering still serves: %d", got.status)
	}

	status, header, body = a.render(map[string]any{"kind": "pdf", "path": "site/index page.html", "paper": "A4", "landscape": true})
	if status != http.StatusOK || header.Get("Content-Type") != "application/pdf" || !strings.HasPrefix(string(body), "%PDF ") {
		t.Fatalf("the PDF answered %d %q %q", status, header.Get("Content-Type"), body)
	}

	if form := fake.last(); form["paperWidth"] != "210mm" || form["paperHeight"] != "297mm" || form["landscape"] != "true" || form["printBackground"] != "true" {
		t.Errorf("the renderer was asked %+v", form)
	}

	if a.render(map[string]any{"kind": "pdf", "path": "site/index page.html"}); fake.last()["preferCssPageSize"] != "true" || fake.last()["paperWidth"] != "210mm" {
		t.Errorf("a PDF without paper does not follow the page: %+v", fake.last())
	}

	refusals := []struct {
		req    map[string]any
		status int
		code   string
	}{
		{map[string]any{"kind": "screenshot", "path": "absent.html"}, http.StatusNotFound, "not_published"},
		{map[string]any{"kind": "screenshot", "path": "notes.txt"}, http.StatusBadRequest, "invalid"},
		{map[string]any{"kind": "screenshot", "path": "../x.html"}, http.StatusBadRequest, "invalid"},
		{map[string]any{"kind": "screenshot", "path": "site/index page.html", "width": 10000}, http.StatusBadRequest, "invalid"},
		{map[string]any{"kind": "pdf", "path": "site/index page.html", "paper": "B5"}, http.StatusBadRequest, "invalid"},
		{map[string]any{"kind": "video", "path": "site/index page.html"}, http.StatusBadRequest, "invalid"},
	}

	for _, refusal := range refusals {
		status, _, body := a.render(refusal.req)

		var failed testkit.APIError
		_ = json.Unmarshal(body, &failed)

		if status != refusal.status || failed.Error.Code != refusal.code {
			t.Errorf("%v answered %d %s", refusal.req, status, body)
		}
	}

	// Someone else's workspace is not found.
	bob := a.Login(testkit.Verified("bob@exemple.fr"))
	theirs := createWorkspace(t, bob, a.storage.ID, "Secret")
	publishAs(t, bob, theirs, map[string]string{"secret.html": "secret de bob"})

	if status, body := a.client.Raw(http.MethodPost, "/api/workspaces/"+theirs+"/render", map[string]any{"kind": "screenshot", "path": "secret.html"}); status != http.StatusNotFound {
		t.Errorf("rendering the workspace of bob answered %d %s", status, body)
	}
}

// Without an active extension that holds the capability render, nothing is
// rendered, even with the capability preview.
func TestRenderNeedsTheCapability(t *testing.T) {
	a, fake := newRenderApp(t, "preview")
	publishAs(t, a.client, a.ws, map[string]string{"index.html": "<h1>Accueil</h1>"})

	if status, _, body := a.render(map[string]any{"kind": "screenshot", "path": "index.html"}); status != http.StatusForbidden {
		t.Errorf("a rendering without the capability answered %d %s", status, body)
	}

	if len(fake.forms) != 0 {
		t.Errorf("the renderer was called: %+v", fake.forms)
	}
}

// Without a configured renderer, the route says so.
func TestRenderUnavailable(t *testing.T) {
	a := newAgentApp(t, 64000)
	a.install(pack(t, htmlManifest("viewers", "render"), nil))
	publishAs(t, a.client, a.ws, map[string]string{"index.html": "<h1>Accueil</h1>"})

	if status, _, body := a.render(map[string]any{"kind": "screenshot", "path": "index.html"}); status != http.StatusServiceUnavailable || !strings.Contains(string(body), "render_unavailable") {
		t.Errorf("a rendering without renderer answered %d %s", status, body)
	}
}

// A page the renderer cannot load gives a failure that names no token.
func TestRenderFailure(t *testing.T) {
	a, _ := newRenderApp(t, "render")
	publishAs(t, a.client, a.ws, map[string]string{"broken.html": "<h1>Accueil</h1>"})

	status, _, body := a.render(map[string]any{"kind": "screenshot", "path": "broken.html"})
	if status != http.StatusBadGateway || !strings.Contains(string(body), "render_failed") || strings.Contains(string(body), "/preview/") {
		t.Errorf("a failed rendering answered %d %s", status, body)
	}
}

// A person runs two renderings at once at most: the third is refused at
// once, and the next one passes once a slot is free.
func TestRenderPerPerson(t *testing.T) {
	a, fake := newRenderApp(t, "render")
	fake.hold = make(chan struct{})
	publishAs(t, a.client, a.ws, map[string]string{"slow.html": "<h1>Lent</h1>", "index.html": "<h1>Accueil</h1>"})

	var (
		wg       sync.WaitGroup
		statuses = make(chan int, 2)
	)

	for range 2 {
		wg.Add(1)

		go func() {
			defer wg.Done()

			status, _, _ := a.render(map[string]any{"kind": "screenshot", "path": "slow.html"})
			statuses <- status
		}()
	}

	// Both are held by the renderer.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		fake.mu.Lock()
		n := len(fake.forms)
		fake.mu.Unlock()

		if n == 2 {
			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("the renderer got %d renderings", n)
		}
	}

	if status, _, body := a.render(map[string]any{"kind": "screenshot", "path": "index.html"}); status != http.StatusTooManyRequests || !strings.Contains(string(body), "render_busy") {
		t.Errorf("a third rendering answered %d %s", status, body)
	}

	close(fake.hold)
	wg.Wait()
	close(statuses)

	for status := range statuses {
		if status != http.StatusOK {
			t.Errorf("a held rendering answered %d", status)
		}
	}

	if status, _, _ := a.render(map[string]any{"kind": "screenshot", "path": "index.html"}); status != http.StatusOK {
		t.Errorf("a rendering after the others answered %d", status)
	}
}
