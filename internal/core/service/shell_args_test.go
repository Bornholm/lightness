package service

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
)

var searchSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"query":          map[string]any{"type": "string", "description": "text to look for"},
		"collection_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		"limit":          map[string]any{"type": "integer"},
		"exact":          map[string]any{"type": "boolean"},
		"filter":         map[string]any{"type": "object"},
	},
	"required": []any{"query"},
}

func TestShellArguments(t *testing.T) {
	for _, c := range []struct {
		name  string
		args  []string
		stdin string
		want  map[string]any
		fails string
	}{
		{name: "simple", args: []string{"--query", "facture", "--limit=3"}, want: map[string]any{"query": "facture", "limit": float64(3)}},
		{name: "boolean", args: []string{"--query", "x", "--exact"}, want: map[string]any{"query": "x", "exact": true}},
		{name: "boolean false", args: []string{"--query", "x", "--exact=false"}, want: map[string]any{"query": "x", "exact": false}},
		{name: "array", args: []string{"--query", "x", "--collection-ids", "a", "--collection_ids", "b"}, want: map[string]any{"query": "x", "collection_ids": []any{"a", "b"}}},
		{name: "object", args: []string{"--query", "x", "--filter", `{"year":2026}`}, want: map[string]any{"query": "x", "filter": map[string]any{"year": float64(2026)}}},
		{name: "stdin", args: []string{"--query", "-"}, stdin: "durand\n", want: map[string]any{"query": "durand"}},
		{name: "json", args: []string{"--json", `{"query":"x","limit":2}`, "--limit", "5"}, want: map[string]any{"query": "x", "limit": float64(5)}},
		{name: "json from stdin", args: []string{"--json", "-"}, stdin: `{"query":"y"}`, want: map[string]any{"query": "y"}},
		{name: "missing", args: []string{"--limit", "3"}, fails: "--query is required"},
		{name: "unknown", args: []string{"--query", "x", "--nope", "1"}, fails: "unknown option --nope"},
		{name: "positional", args: []string{"facture"}, fails: "unexpected argument"},
		{name: "integer", args: []string{"--query", "x", "--limit", "deux"}, fails: "integer"},
		{name: "stdin twice", args: []string{"--query", "-", "--collection_ids", "-"}, fails: "once"},
		{name: "no value", args: []string{"--query"}, fails: "needs a value"},
	} {
		t.Run(c.name, func(t *testing.T) {
			raw, err := shellArguments(searchSchema, c.args, []byte(c.stdin))
			if c.fails != "" {
				if err == nil || !strings.Contains(err.Error(), c.fails) {
					t.Fatalf("got %s, %v; want an error with %q", raw, err, c.fails)
				}

				return
			}

			if err != nil {
				t.Fatalf("%+v", err)
			}

			var got map[string]any
			_ = json.Unmarshal(raw, &got)

			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got %v, want %v", got, c.want)
			}
		})
	}
}

func TestToolHelp(t *testing.T) {
	help := string(toolHelp("amx", "search", RemoteTool{Description: "Recherche hybride.", Input: searchSchema}))

	for _, expected := range []string{"Usage: amx search [options]", "--query <string>", "(required) text to look for",
		"--collection_ids <string>", "repeat for each value", "--exact ", "--json <object>"} {
		if !strings.Contains(help, expected) {
			t.Errorf("the help misses %q:\n%s", expected, help)
		}
	}
}

func TestTemplates(t *testing.T) {
	if _, err := TemplateVariablesOf("Bearer {{secret}} {{ user.email }}"); err != nil {
		t.Errorf("%+v", err)
	}

	for _, bad := range []string{"{{user.password}}", "{{secret", "a }} b", "{{ {{user.id}} }}"} {
		if _, err := TemplateVariablesOf(bad); !errors.Is(err, ErrTemplate) {
			t.Errorf("%q was accepted", bad)
		}
	}

	values := TemplateValues{VarUserName: "Zoé\r\nX-Admin: oui", VarSecret: "k"}

	got, err := renderHeader("{{user.name}} {{secret}}", values)
	if err != nil || got != "Zo%C3%A9%0D%0AX-Admin: oui k" {
		t.Errorf("got %q, %v", got, err)
	}

	if _, err := renderHeader("Bearer {{secret}}", TemplateValues{VarSecret: "a\nb"}); err == nil {
		t.Errorf("a secret with a line break was sent")
	}
}

func TestConvertResult(t *testing.T) {
	result, err := convertResult("image", &port.MCPCallResult{Content: []port.MCPContent{
		{Type: "text", Text: "voici"}, {Type: "image", Data: []byte("png"), MIMEType: "image/png"},
		{Type: "resource_link", Name: "rapport", URI: "https://exemple.fr/r"},
	}})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if result.Content != "voici\n[resource rapport: https://exemple.fr/r]" || len(result.Files) != 1 || result.Files[0].Name != "image-1.png" {
		t.Errorf("got %+v", result)
	}

	structured, _ := convertResult("search", &port.MCPCallResult{Structured: json.RawMessage(`{"items":[]}`)})
	if structured.Content != `{"items":[]}` {
		t.Errorf("the structured content was lost: %+v", structured)
	}

	_, err = convertResult("search", &port.MCPCallResult{IsError: true, Content: []port.MCPContent{{Type: "text", Text: "quota"}}})

	var failure *RemoteFailure
	if !errors.As(err, &failure) || failure.Kind != RemoteFailed || failure.Detail != "quota" {
		t.Errorf("isError gave %+v", err)
	}
}

func TestModelSchemaHidesImposed(t *testing.T) {
	input := `{"type":"object","properties":{"query":{"type":"string"},"workspace_id":{"type":"string"}},"required":["query","workspace_id"]}`

	schema := modelSchema(input, map[string]string{"workspace_id": "{{workspace.id}}"})
	raw, _ := json.Marshal(schema)

	if strings.Contains(string(raw), "workspace_id") {
		t.Errorf("the model sees the imposed argument: %s", raw)
	}

	if SuggestedEffect(model.MCPAnnotations{ReadOnly: true}) != EffectRead || SuggestedEffect(model.MCPAnnotations{}) != EffectModify {
		t.Errorf("the suggestion of the annotations is wrong")
	}
}

// An imposed argument takes the type its property declares: a template only
// writes text, and the schema does not convert.
func TestImposeArguments_Types(t *testing.T) {
	properties := map[string]any{
		"tenant": map[string]any{"type": "integer"},
		"ratio":  map[string]any{"type": "number"},
		"strict": map[string]any{"type": "boolean"},
		"owner":  map[string]any{"type": "string"},
		"free":   map[string]any{},
	}
	imposed := map[string]string{"tenant": "42", "ratio": "0.5", "strict": "true", "owner": "{{user.id}}", "free": "7"}

	raw, err := imposeArguments(json.RawMessage(`{"tenant":1,"query":"q"}`), imposed, properties, TemplateValues{VarUserID: "u1"})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("%+v", err)
	}

	want := map[string]any{"tenant": float64(42), "ratio": 0.5, "strict": true, "owner": "u1", "free": "7", "query": "q"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}

	// A value that does not fit stays a text, for the schema to refuse.
	raw, err = imposeArguments(nil, map[string]string{"tenant": "{{user.id}}"}, properties, TemplateValues{VarUserID: "abc"})
	if err != nil || string(raw) != `{"tenant":"abc"}` {
		t.Errorf("got %s, %v", raw, err)
	}
}
