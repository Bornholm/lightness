package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bornholm/lightness/sdk/plugin"
	"github.com/bornholm/lightness/sdk/plugin/settings"
)

func TestFamilyIsValid(t *testing.T) {
	if err := plugin.CheckSettings(*family()); err != nil {
		t.Fatal(err)
	}
}

// call builds a call with the effective settings of values over the
// defaults, as the server would send them.
func call(t *testing.T, tool string, args any, values map[string]any, turn string, deployment Deployment, allowed ...string) plugin.Call {
	t.Helper()

	instance := map[string]json.RawMessage{}
	for k, v := range values {
		raw, _ := json.Marshal(v)
		instance[k] = raw
	}

	effective, ignored, err := settings.Effective(*family(), instance, nil)
	if err != nil || len(ignored) > 0 {
		t.Fatalf("settings: %v %v", err, ignored)
	}

	arguments, _ := json.Marshal(args)
	dep, _ := json.Marshal(deployment)

	return plugin.Call{Tool: tool, Arguments: arguments, Settings: effective, TurnID: turn, Deployment: dep, AllowedHosts: allowed}
}

func run(t *testing.T, p *webPlugin, c plugin.Call, out any) error {
	t.Helper()

	handler := p.search
	if c.Tool == "web.fetch" {
		handler = p.fetch
	}

	res, err := handler(context.Background(), c)
	if err != nil {
		return err
	}

	if err := json.Unmarshal(res.JSON, out); err != nil {
		t.Fatalf("%s: %v", res.JSON, err)
	}

	return nil
}

func fakeSearXNG(t *testing.T, seen *url.Values) *httptest.Server {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search" || r.URL.Query().Get("format") != "json" {
			http.NotFound(w, r)

			return
		}

		if seen != nil {
			*seen = r.URL.Query()
		}

		_, _ = w.Write([]byte(`{
			"results": [
				{"url": "https://www.service-public.gouv.fr/a", "title": "Démarche A", "content": "Comment faire A.", "publishedDate": "2026-01-02"},
				{"url": "https://www.service-public.gouv.fr/a", "title": "Doublon", "content": ""},
				{"url": "https://blog.exemple.com/b", "title": "Billet B", "content": "Avis sur B."},
				{"url": "https://www.legifrance.gouv.fr/c", "title": "Texte C", "content": "Article C."},
				{"url": "javascript:alert(1)", "title": "Piège"}
			],
			"answers": ["42", {"answer": "Une réponse"}],
			"suggestions": ["démarche a en ligne"]
		}`))
	}))
	t.Cleanup(server.Close)

	return server
}

func TestSearch(t *testing.T) {
	var seen url.Values
	searx := fakeSearXNG(t, &seen)
	deployment := Deployment{SearXNGURL: searx.URL + "/", Language: "fr"}

	p := newPlugin()

	var out SearchOutput
	err := run(t, p, call(t, "web.search", map[string]any{"query": " démarche a ", "max_results": 2},
		map[string]any{"domains": plugin.ListRule{Deny: []string{"*.exemple.com"}}, "safe_search": "strict"},
		"turn-1", deployment, "127.0.0.1"), &out)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if seen.Get("q") != "démarche a" || seen.Get("safesearch") != "2" || seen.Get("language") != "fr" || seen.Get("categories") != "general" {
		t.Errorf("SearXNG received %v", seen)
	}

	if len(out.Results) != 2 || out.Results[0].Title != "Démarche A" || out.Results[0].Published != "2026-01-02" || out.Results[1].Title != "Texte C" {
		t.Errorf("results = %+v", out.Results)
	}

	// The blog is denied; the duplicate and the javascript: address are
	// dropped without being counted.
	if out.Note != untrustedNote {
		t.Errorf("the results carry no warning: %q", out.Note)
	}
	if out.Hidden != 1 || strings.Join(out.Answers, "|") != "42|Une réponse" || len(out.Suggestions) != 1 {
		t.Errorf("out = %+v", out)
	}

	// Past the limit, a denied result is not counted: it would not have
	// been shown anyway.
	out = SearchOutput{}
	err = run(t, p, call(t, "web.search", map[string]any{"query": "démarche a", "max_results": 1},
		map[string]any{"domains": plugin.ListRule{Deny: []string{"*.exemple.com"}}}, "", deployment, "127.0.0.1"), &out)
	if err != nil || len(out.Results) != 1 || out.Hidden != 0 {
		t.Errorf("hidden past the limit: %+v, %v", out, err)
	}
}

func TestSearchBudgetAndSwitches(t *testing.T) {
	searx := fakeSearXNG(t, nil)
	deployment := Deployment{SearXNGURL: searx.URL}
	p := newPlugin()

	values := map[string]any{"max_searches_per_turn": 2}
	args := map[string]any{"query": "a"}

	var out SearchOutput
	for i := range 2 {
		if err := run(t, p, call(t, "web.search", args, values, "turn-1", deployment, "127.0.0.1"), &out); err != nil {
			t.Fatalf("search %d: %v", i, err)
		}
	}

	if err := run(t, p, call(t, "web.search", args, values, "turn-1", deployment, "127.0.0.1"), &out); err == nil || !strings.Contains(err.Error(), "already made 2 searches") {
		t.Errorf("a third search of the turn: %v", err)
	}

	// Another turn has its own count, and a call outside a turn none.
	for _, turn := range []string{"turn-2", "", ""} {
		if err := run(t, p, call(t, "web.search", args, values, turn, deployment, "127.0.0.1"), &out); err != nil {
			t.Errorf("turn %q: %v", turn, err)
		}
	}

	if err := run(t, p, call(t, "web.search", args, map[string]any{"search": false}, "turn-3", deployment, "127.0.0.1"), &out); err == nil {
		t.Error("a disabled search ran")
	}

	if err := run(t, p, call(t, "web.search", args, nil, "turn-3", Deployment{}, "127.0.0.1"), &out); err == nil {
		t.Error("a search ran without a SearXNG instance")
	}

	// Without the admission of the operator, the instance on the loopback
	// interface is out of reach.
	if err := run(t, p, call(t, "web.search", args, nil, "turn-4", deployment), &out); err == nil || !strings.Contains(err.Error(), "not reachable") {
		t.Errorf("an internal search service was reached: %v", err)
	}
}

const article = `<!doctype html><html><head><title>Les démarches</title><meta property="og:site_name" content="Service public">
<meta property="article:published_time" content="2026-03-04T10:00:00Z"></head><body>
<nav><a href="/">Accueil</a> <a href="/menu">Menu</a></nav>
<article><h1>Les démarches</h1>
<p>Pour faire une démarche en ligne, il faut d'abord créer un compte sur le site, puis remplir le formulaire qui correspond à la situation.
Chaque étape est expliquée en détail, avec les pièces justificatives à fournir et les délais habituels de traitement.</p>
<p>Le dossier se suit ensuite depuis l'espace personnel, où chaque message du service apparaît. Voir <a href="/aide">l'aide</a>.</p>
<p>En cas de difficulté, un conseiller répond par téléphone aux heures d'ouverture, et un point d'accueil reçoit sur rendez-vous.</p>
</article><footer>Mentions légales</footer></body></html>`

func pages(t *testing.T) *httptest.Server {
	t.Helper()

	mux := http.NewServeMux()
	mux.HandleFunc("/article", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(article))
	})
	mux.HandleFunc("/latin1", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=iso-8859-1")
		_, _ = w.Write([]byte("caf\xe9 cr\xe8me"))
	})
	mux.HandleFunc("/untyped", func(w http.ResponseWriter, _ *http.Request) {
		// No Content-Type at all: the server would sniff one otherwise.
		w.Header()["Content-Type"] = nil
		_, _ = w.Write([]byte(strings.ReplaceAll(strings.Replace(article, "<head>", `<head><meta charset="iso-8859-1">`, 1), "é", "\xe9")))
	})
	mux.HandleFunc("/long", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		for i := range 4000 {
			_, _ = fmt.Fprintf(w, "ligne %04d du texte\n", i)
		}
	})
	mux.HandleFunc("/pdf", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = w.Write([]byte("%PDF-1.7"))
	})
	mux.HandleFunc("/missing", http.NotFound)
	mux.HandleFunc("/away", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, r.URL.Query().Get("to"), http.StatusFound)
	})

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	return server
}

func TestFetch(t *testing.T) {
	site := pages(t)
	p := newPlugin()

	fetch := func(args map[string]any, values map[string]any) (FetchOutput, error) {
		var out FetchOutput
		err := run(t, p, call(t, "web.fetch", args, values, "", Deployment{}, "127.0.0.1", "localhost"), &out)

		return out, err
	}

	out, err := fetch(map[string]any{"url": site.URL + "/article#top"}, nil)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if out.Title != "Les démarches" || out.Site != "Service public" || out.Published != "2026-03-04" || out.ContentType != "text/html" {
		t.Errorf("out = %+v", out)
	}
	if !strings.Contains(out.Content, "créer un compte") || strings.Contains(out.Content, "Mentions légales") || !strings.Contains(out.Content, "("+site.URL+"/aide)") {
		t.Errorf("content = %s", out.Content)
	}
	if out.URL != site.URL+"/article" || out.FinalURL != "" || out.Note == "" {
		t.Errorf("out = %+v", out)
	}

	if out, err := fetch(map[string]any{"url": site.URL + "/latin1"}, nil); err != nil || out.Content != "café crème" {
		t.Errorf("latin1 = %q, %v", out.Content, err)
	}

	// A page served without a type keeps the charset of its meta tag.
	if out, err := fetch(map[string]any{"url": site.URL + "/untyped"}, nil); err != nil || out.ContentType != "text/html" || !strings.Contains(out.Content, "é") || strings.Contains(out.Content, "\uFFFD") {
		t.Errorf("untyped = %q %q, %v", out.ContentType, out.Content, err)
	}

	// A long text comes in parts, cut at a line.
	out, err = fetch(map[string]any{"url": site.URL + "/long"}, map[string]any{"max_result_chars": 1000})
	if err != nil {
		t.Fatal(err)
	}
	if out.NextStart == 0 || out.NextStart > 1000 || !strings.HasSuffix(out.Content, "\n") || out.TotalChars != 80000 {
		t.Errorf("first part: next %d, total %d, ends %q", out.NextStart, out.TotalChars, out.Content[len(out.Content)-5:])
	}

	next, err := fetch(map[string]any{"url": site.URL + "/long", "start": out.NextStart, "max_chars": 200}, map[string]any{"max_result_chars": 1000})
	if err != nil || !strings.HasPrefix(next.Content, "ligne 00") || next.Start != out.NextStart || len([]rune(next.Content)) > 200 {
		t.Errorf("second part: %+v, %v", next, err)
	}

	// The page is read up to the size the administrator allows.
	out, err = fetch(map[string]any{"url": site.URL + "/long"}, map[string]any{"max_page_bytes": 16 << 10})
	if err != nil || !out.PageTruncated || out.TotalChars != 16<<10 {
		t.Errorf("truncated: %v, %d chars, %v", out.PageTruncated, out.TotalChars, err)
	}

	refused := map[string]struct {
		args   map[string]any
		values map[string]any
		want   string
	}{
		"pdf":            {map[string]any{"url": site.URL + "/pdf"}, nil, "application/pdf document"},
		"missing":        {map[string]any{"url": site.URL + "/missing"}, nil, "answered 404"},
		"scheme":         {map[string]any{"url": "file:///etc/passwd"}, nil, "http or https"},
		"credentials":    {map[string]any{"url": strings.Replace(site.URL, "://", "://alice:secret@", 1)}, nil, "user name"},
		"denied domain":  {map[string]any{"url": site.URL + "/article"}, map[string]any{"domains": plugin.ListRule{Allow: []string{"*.gouv.fr"}}}, "does not allow reading pages of 127.0.0.1"},
		"disabled":       {map[string]any{"url": site.URL + "/article"}, map[string]any{"fetch": false}, "disabled"},
		"redirect away":  {map[string]any{"url": site.URL + "/away?to=" + url.QueryEscape(strings.Replace(site.URL, "127.0.0.1", "localhost", 1)+"/article")}, map[string]any{"domains": plugin.ListRule{Allow: []string{"127.0.0.1"}}}, "redirects to localhost"},
		"redirect file:": {map[string]any{"url": site.URL + "/away?to=file:///etc/passwd"}, nil, "refusing a redirect"},
	}

	for name, c := range refused {
		if _, err := fetch(c.args, c.values); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}

	// A redirect within the allowed domains is followed and said.
	out, err = fetch(map[string]any{"url": site.URL + "/away?to=/article"}, nil)
	if err != nil || out.FinalURL != site.URL+"/article" || out.Title != "Les démarches" {
		t.Errorf("redirect: %+v, %v", out, err)
	}
}

// Without the admission of the operator, a page on an internal address is
// out of reach, whatever the domain rules say.
func TestFetchRefusesInternalAddresses(t *testing.T) {
	site := pages(t)
	p := newPlugin()

	var out FetchOutput
	err := run(t, p, call(t, "web.fetch", map[string]any{"url": site.URL + "/article"}, nil, "", Deployment{}), &out)
	if err == nil || !strings.Contains(err.Error(), "not reachable") {
		t.Errorf("an internal page was read: %v", err)
	}
}

func TestWindow(t *testing.T) {
	text := strings.Repeat("abcd efgh\n", 10)

	// The cut moves back to the end of a line within the last fifth.
	part, start, next, total := window(text, 0, 22)
	if part != "abcd efgh\nabcd efgh\n" || start != 0 || next != 20 || total != 100 {
		t.Errorf("window = %q %d %d %d", part, start, next, total)
	}

	// Else to the end of a word.
	if part, _, next, _ := window(text, 0, 25); part != "abcd efgh\nabcd efgh\nabcd " || next != 25 {
		t.Errorf("word = %q %d", part, next)
	}

	if part, _, next, _ := window(text, 95, 25); part != "efgh\n" || next != 0 {
		t.Errorf("last = %q %d", part, next)
	}

	if part, _, next, _ := window(text, 200, 25); part != "" || next != 0 {
		t.Errorf("past the end = %q %d", part, next)
	}
}

func TestCleanMarkdown(t *testing.T) {
	in := "Lyon\n\n\n\n[](https://a.org/Fichier:x.jpg)  \nEn haut, [Pont](https://a.org/Pont_%28Lyon%29 \"Pont (Lyon)\") et [B](https://a.org/b_(c) \"B\").[](https://a.org/f.svg \"Drapeau\")[France](https://a.org/France)"
	want := "Lyon\n\n  \nEn haut, [Pont](https://a.org/Pont_%28Lyon%29) et [B](https://a.org/b_(c)).[France](https://a.org/France)"

	if got := cleanMarkdown(in); got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

// A turn reads a long text in parts from one read of the page, counted once.
// Another turn reads it again.
func TestFetchCacheOfTheTurn(t *testing.T) {
	var hits atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)

		if r.URL.Path == "/app" {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><head><title>App</title></head><body><div id="root"></div><script src="/app.js"></script></body></html>`))

			return
		}

		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte(strings.Repeat("une ligne de texte\n", 500)))
	}))
	t.Cleanup(server.Close)

	p := newPlugin()
	values := map[string]any{"max_result_chars": 1000, "max_fetches_per_turn": 1}

	start := 0
	for part := range 3 {
		var out FetchOutput
		if err := run(t, p, call(t, "web.fetch", map[string]any{"url": server.URL + "/long", "start": start}, values, "turn-1", Deployment{}, "127.0.0.1"), &out); err != nil {
			t.Fatalf("part %d: %v", part, err)
		}

		start = out.NextStart
	}

	if hits.Load() != 1 {
		t.Errorf("the page was read %d times", hits.Load())
	}

	var out FetchOutput
	if err := run(t, p, call(t, "web.fetch", map[string]any{"url": server.URL + "/long"}, values, "turn-2", Deployment{}, "127.0.0.1"), &out); err != nil {
		t.Fatal(err)
	}

	if hits.Load() != 2 {
		t.Errorf("another turn read the page from the cache of the first")
	}

	// A page built by a script says so.
	if err := run(t, p, call(t, "web.fetch", map[string]any{"url": server.URL + "/app"}, nil, "turn-3", Deployment{}, "127.0.0.1"), &out); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(out.Note, "JavaScript") {
		t.Errorf("note = %q", out.Note)
	}
}

// Writing a page again while the cache is full evicts others, and keeps the
// count of the bytes right.
func TestCacheRewrite(t *testing.T) {
	c := newPageCache()
	now := time.Unix(1000, 0)
	c.now = func() time.Time { return now }

	half := strings.Repeat("x", maxCachedBytes/2-16)
	a, b := cacheKey{turn: "t", url: "a"}, cacheKey{turn: "t", url: "b"}

	c.put(a, page{Content: half})
	now = now.Add(time.Second)
	c.put(b, page{Content: half})
	now = now.Add(time.Second)
	c.put(a, page{Content: half + "y"})

	total := 0
	for _, v := range c.pages {
		total += v.size
	}
	if c.size != total || c.size > maxCachedBytes {
		t.Errorf("size %d, pages hold %d", c.size, total)
	}
	if _, ok := c.get(a); !ok {
		t.Error("the page written last left the cache")
	}
}

// A caller cancelled while it waits gives its slot back.
func TestPaceGivesBackACancelledSlot(t *testing.T) {
	p := newPace()

	if err := p.wait(context.Background(), "https://a.fr/"); err != nil {
		t.Fatal(err)
	}
	first := p.last["https://a.fr/"]

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := p.wait(ctx, "https://a.fr/"); err == nil {
		t.Fatal("a cancelled wait succeeded")
	}

	if !p.last["https://a.fr/"].Equal(first) {
		t.Errorf("the cancelled call kept its slot: %v, want %v", p.last["https://a.fr/"], first)
	}
}
