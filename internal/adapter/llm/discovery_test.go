package llm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

func discover(t *testing.T, handler http.HandlerFunc) ([]model.DiscoveredModel, error) {
	t.Helper()

	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	return Discovery{}.Discover(context.Background(), &model.LLMProvider{Name: "p", Kind: "openai", BaseURL: server.URL + "/v1"}, "secret-token")
}

func TestDiscover_ReadsTheCards(t *testing.T) {
	models, err := discover(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer secret-token" {
			http.Error(w, "unexpected request", http.StatusBadRequest)

			return
		}

		_, _ = w.Write([]byte(`{"data":[
			{"id":"a","name":"Modèle A","context_length":1000,"top_provider":{"context_length":2000,"max_completion_tokens":300}},
			{"id":"b","per_request_limits":{"completion_tokens":50}},
			{"id":"a"},
			{"id":"avec espace"},
			{"id":""},
			{"id":"c","name":"mauvais\u0007nom","context_length":-5},
			{"id":"d","name":"Modèle D","type":"chat","limit":{"context":1000000,"output":384000},"modalities":{"output":["text"]}},
			{"id":"plongement","type":"embedding","limit":{"context":8000}},
			{"id":"aiguilleur","type":"decision"},
			{"id":"dessin","modalities":{"output":["image"]}}
		]}`))
	})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	want := []model.DiscoveredModel{
		{Name: "a", Label: "Modèle A", ContextWindow: 2000, MaxOutputTokens: 300},
		{Name: "b", Label: "b", MaxOutputTokens: 50},
		{Name: "c", Label: "c"},
		{Name: "d", Label: "Modèle D", ContextWindow: 1000000, MaxOutputTokens: 384000},
	}

	if len(models) != len(want) {
		t.Fatalf("got %+v", models)
	}

	for i := range want {
		if models[i] != want[i] {
			t.Errorf("model %d: got %+v, want %+v", i, models[i], want[i])
		}
	}
}

func TestDiscover_Failures(t *testing.T) {
	_, err := discover(t, func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", http.StatusUnauthorized) })
	if !errors.Is(err, port.ErrDiscoveryRefused) {
		t.Errorf("a 401 is a refusal, got %v", err)
	}

	_, err = discover(t, func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "down", http.StatusBadGateway) })
	if err == nil || errors.Is(err, port.ErrDiscoveryRefused) {
		t.Errorf("a 502 is a failure and no refusal, got %v", err)
	}

	_, err = discover(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>")) })
	if err == nil {
		t.Errorf("a listing that is no JSON was accepted")
	}

	_, err = discover(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"` + strings.Repeat("x", maxDiscoveryBytes) + `"}]}`))
	})
	if err == nil {
		t.Errorf("a listing over the size limit was accepted")
	}

	if _, err := (Discovery{}).Discover(context.Background(), &model.LLMProvider{Kind: "anthropic", BaseURL: "https://exemple.fr"}, "k"); err == nil {
		t.Errorf("a kind without an OpenAI listing was accepted")
	}
}

// A redirect to another host must not carry the credential there.
func TestDiscover_RedirectStaysOnTheOrigin(t *testing.T) {
	var reached atomic.Bool

	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached.Store(true)
		_, _ = w.Write([]byte(`{"data":[{"id":"piège"}]}`))
	}))
	defer other.Close()

	models, err := discover(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/v1/models", http.StatusTemporaryRedirect)
	})
	if err == nil || len(models) != 0 {
		t.Errorf("the redirect was followed: %+v", models)
	}

	if reached.Load() {
		t.Errorf("the other host received the request")
	}
}

func TestDiscover_CapsTheNumberOfModels(t *testing.T) {
	var body strings.Builder

	body.WriteString(`{"data":[`)
	for i := range maxDiscoveredModels + 50 {
		if i > 0 {
			body.WriteString(",")
		}
		body.WriteString(`{"id":"m` + strings.Repeat("0", i%7) + string(rune('a'+i%26)) + strings.Repeat("z", i/26) + `"}`)
	}
	body.WriteString(`]}`)

	models, err := discover(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body.String())) })
	if err != nil || len(models) > maxDiscoveredModels {
		t.Errorf("got %d models, %v", len(models), err)
	}
}
