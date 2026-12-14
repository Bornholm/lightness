package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

const (
	// discoveryTimeout bounds one listing: it runs while a page waits.
	discoveryTimeout = 10 * time.Second
	// maxDiscoveryBytes and maxDiscoveredModels bound what a provider can
	// make the server read and keep.
	maxDiscoveryBytes   = 2 << 20
	maxDiscoveredModels = 500
	maxModelNameLength  = 200
)

// SupportsDiscovery reports whether a provider kind lists its models the
// way OpenAI does, at "<base URL>/models" with a bearer credential.
func SupportsDiscovery(kind string) bool {
	return slices.Contains(bearerKinds, kind)
}

// Discovery implements port.ModelDiscovery over "GET <base URL>/models".
type Discovery struct {
	// Transport is the transport under the origin guard. The default one
	// when nil.
	Transport http.RoundTripper
}

// modelCard is what the listing gives for one model. OpenAI gives the
// identifier only. OpenRouter, and the gateways that follow it, add a name
// and the windows.
type modelCard struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	ContextLength int    `json:"context_length"`
	Architecture  struct {
		OutputModalities []string `json:"output_modalities"`
	} `json:"architecture"`
	PerRequestLimits struct {
		CompletionTokens int `json:"completion_tokens"`
	} `json:"per_request_limits"`
	TopProvider struct {
		ContextLength       int `json:"context_length"`
		MaxCompletionTokens int `json:"max_completion_tokens"`
	} `json:"top_provider"`
	// Type, Limit and Modalities are how the listings in the format of
	// models.dev, such as the one of OpenCode, describe a model.
	Type  string `json:"type"`
	Limit struct {
		Context int `json:"context"`
		Output  int `json:"output"`
	} `json:"limit"`
	Modalities struct {
		Output []string `json:"output"`
	} `json:"modalities"`
	// Xolo tells the routes a model answers. Only "completion" models, or
	// models that do not say, can hold a conversation.
	Xolo struct {
		Kind string `json:"kind"`
	} `json:"xolo"`
}

func (d Discovery) Discover(ctx context.Context, p *model.LLMProvider, credential string) ([]model.DiscoveredModel, error) {
	if !SupportsDiscovery(p.Kind) {
		return nil, errors.Errorf("provider kind %q does not list its models", p.Kind)
	}

	base, err := url.Parse(p.BaseURL)
	if err != nil || base.Scheme == "" || base.Host == "" {
		return nil, errors.Errorf("provider %q has an invalid base URL", p.Name)
	}

	ctx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(p.BaseURL, "/")+"/models", nil)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	req.Header.Set("Authorization", "Bearer "+credential)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", UserAgent)

	next := d.Transport
	if next == nil {
		next = http.DefaultTransport
	}

	// The guard sees every request of the client, redirects included: the
	// credential never follows one to another host.
	client := &http.Client{Transport: &originGuard{origin: base, next: next}}

	res, err := client.Do(req)
	if err != nil {
		return nil, errors.Wrap(err, "could not list the models of the provider")
	}
	defer res.Body.Close()

	if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden {
		return nil, errors.Wrapf(port.ErrDiscoveryRefused, "the provider answered %d", res.StatusCode)
	}

	if res.StatusCode != http.StatusOK {
		return nil, errors.Errorf("the provider answered %d to the listing of its models", res.StatusCode)
	}

	raw, err := io.ReadAll(io.LimitReader(res.Body, maxDiscoveryBytes+1))
	if err != nil {
		return nil, errors.WithStack(err)
	}

	if len(raw) > maxDiscoveryBytes {
		return nil, errors.New("the listing of the models of the provider is too large")
	}

	var listing struct {
		Data []modelCard `json:"data"`
	}

	if err := json.Unmarshal(raw, &listing); err != nil {
		return nil, errors.Wrap(err, "the listing of the models of the provider is not valid JSON")
	}

	models := make([]model.DiscoveredModel, 0, len(listing.Data))
	seen := map[string]bool{}

	for _, card := range listing.Data {
		if len(models) == maxDiscoveredModels {
			break
		}

		if !usableName(card.ID) || seen[card.ID] || !converses(card) {
			continue
		}

		seen[card.ID] = true

		discovered := model.DiscoveredModel{
			Name:            card.ID,
			Label:           label(card),
			ContextWindow:   max(card.ContextLength, card.TopProvider.ContextLength, card.Limit.Context, 0),
			MaxOutputTokens: max(card.TopProvider.MaxCompletionTokens, card.Limit.Output, 0),
		}

		if discovered.MaxOutputTokens == 0 {
			discovered.MaxOutputTokens = max(card.PerRequestLimits.CompletionTokens, 0)
		}

		models = append(models, discovered)
	}

	return models, nil
}

// usableName keeps the names that can sit in an identifier and on a page.
// The link entry is reserved.
func usableName(name string) bool {
	if name == "" || len(name) > maxModelNameLength || name == model.DiscoveredLink || name == model.DiscoveredAll {
		return false
	}

	return !strings.ContainsFunc(name, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) })
}

// otherTypes are the types of models that answer no chat request.
var otherTypes = []string{"embedding", "embeddings", "decision", "moderation", "rerank", "image", "audio", "speech", "transcription"}

// converses drops the models that say they produce no text or answer
// another route than completions.
func converses(card modelCard) bool {
	if card.Xolo.Kind != "" && card.Xolo.Kind != "completion" {
		return false
	}

	// A listing that sorts its models by type names the ones that hold no
	// conversation. A type this list does not know stays.
	if slices.Contains(otherTypes, strings.ToLower(card.Type)) {
		return false
	}

	for _, modalities := range [][]string{card.Architecture.OutputModalities, card.Modalities.Output} {
		if len(modalities) > 0 && !slices.Contains(modalities, "text") {
			return false
		}
	}

	return true
}

func label(card modelCard) string {
	name := strings.TrimSpace(card.Name)
	if name == "" || len(name) > maxModelNameLength || strings.ContainsFunc(name, unicode.IsControl) {
		return card.ID
	}

	return name
}

var _ port.ModelDiscovery = Discovery{}
