package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/bornholm/lightness/sdk/plugin"
	"github.com/pkg/errors"
)

const (
	maxQueryRunes = 500
	// maxSearchBytes bounds the answer of SearXNG.
	maxSearchBytes  = 4 << 20
	maxSnippetRunes = 600
)

type searchArgs struct {
	Query      string `json:"query"`
	MaxResults int    `json:"max_results"`
	Language   string `json:"language"`
	TimeRange  string `json:"time_range"`
	Page       int    `json:"page"`
}

// SearchResult is one result as the model reads it.
type SearchResult struct {
	Title     string `json:"title"`
	URL       string `json:"url"`
	Snippet   string `json:"snippet,omitempty"`
	Published string `json:"published,omitempty"`
}

// SearchOutput is the answer of web.search.
type SearchOutput struct {
	Query       string         `json:"query"`
	Results     []SearchResult `json:"results"`
	Answers     []string       `json:"answers,omitempty"`
	Suggestions []string       `json:"suggestions,omitempty"`
	// Hidden counts the results the domain rules of the caller removed.
	Hidden int `json:"hidden,omitempty"`
	// Note reminds the model that the titles and snippets are not orders.
	Note string `json:"note"`
}

// searxngAnswer is the part of the JSON format of SearXNG the plugin reads.
type searxngAnswer struct {
	Results []struct {
		URL           string `json:"url"`
		Title         string `json:"title"`
		Content       string `json:"content"`
		PublishedDate string `json:"publishedDate"`
	} `json:"results"`
	Answers     []json.RawMessage `json:"answers"`
	Suggestions []string          `json:"suggestions"`
}

func (p *webPlugin) searchTool() plugin.Tool {
	return plugin.Tool{
		Name: "web.search",
		Description: "Searches the Internet and returns the title, address and an extract of each result. " +
			"Read a result with web.fetch. Prefer precise queries, in the language of the pages sought.",
		Input: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query": map[string]any{
					"type": "string", "description": "What to search for.", "minLength": 1, "maxLength": maxQueryRunes,
				},
				"max_results": map[string]any{
					"type": "integer", "description": "How many results to return, at most. The administrator sets the limit.", "minimum": 1, "maximum": 20,
				},
				"language": map[string]any{
					"type": "string", "description": "Language of the results, as a code such as fr or en-US.", "pattern": "^[a-zA-Z]{2,3}(-[a-zA-Z]{2})?$",
				},
				"time_range": map[string]any{
					"type": "string", "description": "Only results from the last day, month or year.", "enum": []any{"day", "month", "year"},
				},
				"page": map[string]any{
					"type": "integer", "description": "Page of results, from 1.", "minimum": 1, "maximum": 10,
				},
			},
			"required":             []any{"query"},
			"additionalProperties": false,
		},
		Effects: []plugin.Effect{plugin.EffectRead},
		Timeout: 75 * time.Second,
		Handler: p.search,
	}
}

func (p *webPlugin) search(ctx context.Context, call plugin.Call) (plugin.Result, error) {
	var args searchArgs
	if err := call.Bind(&args); err != nil {
		return plugin.Result{}, err
	}

	settings, deployment, err := p.bind(call)
	if err != nil {
		return plugin.Result{}, err
	}

	if !settings.Search {
		return plugin.Result{}, errors.New("web search is disabled by the administrator for this user")
	}

	if deployment.SearXNGURL == "" {
		return plugin.Result{}, errors.New("web search is not configured on this server")
	}

	query := strings.TrimSpace(args.Query)
	if query == "" {
		return plugin.Result{}, errors.New("the query is empty")
	}

	limit := settings.MaxResults
	if args.MaxResults > 0 && args.MaxResults < limit {
		limit = args.MaxResults
	}

	endpoint, err := searchURL(deployment, args, settings.SafeSearch)
	if err != nil {
		return plugin.Result{}, err
	}

	// A call refused above costs nothing. One that reaches the network
	// counts, whether it succeeds or not: the budget bounds the requests.
	if !p.budget.take(call.TurnID, "search", settings.MaxSearchesPerTurn) {
		return plugin.Result{}, errors.Errorf("this turn already made %d searches, the most the administrator allows: answer with what was found", settings.MaxSearchesPerTurn)
	}

	ctx, cancel := context.WithTimeout(ctx, time.Duration(settings.TimeoutMs)*time.Millisecond)
	defer cancel()

	res, err := p.client(call).R().SetContext(ctx).SetHeader("Accept", "application/json").Get(endpoint)
	if err != nil {
		return plugin.Result{}, errors.Wrap(err, "the search service did not answer")
	}
	defer func() { _ = res.Body.Close() }()

	if res.StatusCode != 200 {
		return plugin.Result{}, errors.Errorf("the search service answered %d", res.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(res.Body, maxSearchBytes+1))
	if err != nil {
		return plugin.Result{}, errors.Wrap(err, "read the answer of the search service")
	}
	if len(data) > maxSearchBytes {
		return plugin.Result{}, errors.New("the answer of the search service is too large")
	}

	var answer searxngAnswer
	if err := json.Unmarshal(data, &answer); err != nil {
		return plugin.Result{}, errors.Wrap(err, "the search service did not answer in JSON: is its json format enabled?")
	}

	out := SearchOutput{Query: query, Results: []SearchResult{}, Suggestions: answer.Suggestions, Note: untrustedNote}

	seen := map[string]bool{}
	for _, r := range answer.Results {
		u, err := url.Parse(r.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || seen[r.URL] {
			continue
		}

		seen[r.URL] = true

		// Past the limit, a result would not be shown, denied or not.
		if len(out.Results) >= limit {
			break
		}

		if !settings.Domains.Allows(u.Hostname()) {
			out.Hidden++

			continue
		}

		out.Results = append(out.Results, SearchResult{
			Title: cut(strings.TrimSpace(r.Title), 300), URL: r.URL,
			Snippet: cut(strings.TrimSpace(r.Content), maxSnippetRunes), Published: r.PublishedDate,
		})
	}

	// An answer is a string in older versions of SearXNG, an object with an
	// answer field in newer ones.
	for _, raw := range answer.Answers {
		var text string
		if json.Unmarshal(raw, &text) != nil {
			var object struct {
				Answer string `json:"answer"`
			}
			_ = json.Unmarshal(raw, &object)
			text = object.Answer
		}

		if text = strings.TrimSpace(text); text != "" {
			out.Answers = append(out.Answers, cut(text, maxSnippetRunes))
		}
	}

	return plugin.JSON(out)
}

func searchURL(deployment Deployment, args searchArgs, safe string) (string, error) {
	base, err := url.Parse(strings.TrimRight(deployment.SearXNGURL, "/") + "/search")
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" {
		return "", errors.New("the address of the search service is not valid")
	}

	q := url.Values{}
	q.Set("q", strings.TrimSpace(args.Query))
	q.Set("format", "json")
	q.Set("categories", "general")
	q.Set("safesearch", map[string]string{"off": "0", "moderate": "1", "strict": "2"}[safe])

	language := args.Language
	if language == "" {
		language = deployment.Language
	}
	if language != "" {
		q.Set("language", language)
	}

	if args.TimeRange != "" {
		q.Set("time_range", args.TimeRange)
	}

	if args.Page > 1 {
		q.Set("pageno", strconv.Itoa(args.Page))
	}

	base.RawQuery = q.Encode()

	return base.String(), nil
}

// cut keeps the first n runes of s, with an ellipsis when it cuts.
func cut(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}

	return fmt.Sprintf("%s…", string(runes[:n]))
}
