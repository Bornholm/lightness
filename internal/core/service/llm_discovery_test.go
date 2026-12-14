package service

import (
	"context"
	"testing"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

type fixedSecret string

func (s fixedSecret) Resolve(context.Context, string) (string, error) { return string(s), nil }

// scriptedDiscovery answers each listing with the next step of its script.
type scriptedDiscovery struct {
	calls int
	steps []func() ([]model.DiscoveredModel, error)
}

func (d *scriptedDiscovery) Discover(context.Context, *model.LLMProvider, string) ([]model.DiscoveredModel, error) {
	step := d.steps[min(d.calls, len(d.steps)-1)]
	d.calls++

	return step()
}

func TestDiscovered_CacheAndOutage(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)

	ok := func(names ...string) func() ([]model.DiscoveredModel, error) {
		return func() ([]model.DiscoveredModel, error) {
			models := make([]model.DiscoveredModel, 0, len(names))
			for _, name := range names {
				models = append(models, model.DiscoveredModel{Name: name})
			}

			return models, nil
		}
	}
	down := func() ([]model.DiscoveredModel, error) { return nil, errors.New("down") }
	refuse := func() ([]model.DiscoveredModel, error) { return nil, errors.WithStack(port.ErrDiscoveryRefused) }

	discovery := &scriptedDiscovery{steps: []func() ([]model.DiscoveredModel, error){ok("a"), down, ok("a", "b"), refuse, down}}

	llm := &LLM{Secrets: fixedSecret("key"), Discovery: discovery, Now: func() time.Time { return now }}
	principal := &Principal{User: &model.User{ID: "u1"}}
	provider := &model.LLMProvider{
		ID: "p1", Kind: "openai", AuthMode: model.AuthAPIKey, Enabled: true,
		DiscoverModels: true, DefaultContextWindow: 1000, DefaultMaxOutputTokens: 5000,
	}

	expect := func(step string, wantModels, wantCalls int, wantErr bool) {
		t.Helper()

		models, err := llm.Discovered(ctx, principal, provider)
		if len(models) != wantModels || discovery.calls != wantCalls || (err != nil) != wantErr {
			t.Fatalf("%s: got %d models, %d calls, error %v", step, len(models), discovery.calls, err)
		}
	}

	expect("first listing", 1, 1, false)

	// A default output that does not fit the window is cut down.
	if models, _ := llm.Discovered(ctx, principal, provider); models[0].ContextWindow != 1000 || models[0].MaxOutputTokens != 250 || models[0].ID != "p1/a" {
		t.Fatalf("unexpected sizing: %+v", models[0])
	}

	now = now.Add(discoveryFresh - time.Second)
	expect("still fresh", 1, 1, false)

	// The provider is down: the listing kept so far still serves, and the
	// provider is not asked again at once.
	now = now.Add(2 * time.Second)
	expect("stale during an outage", 1, 2, false)
	expect("no retry right away", 1, 2, false)

	now = now.Add(discoveryRetry)
	expect("back up", 2, 3, false)

	// A refusal drops the listing: the provider answered, and said no.
	now = now.Add(discoveryFresh)
	expect("refused", 0, 4, true)

	now = now.Add(discoveryRetry)
	expect("down with nothing kept", 0, 5, true)

	// A saved provider is asked again, whatever was kept.
	provider.UpdatedAt = now
	discovery.steps = []func() ([]model.DiscoveredModel, error){ok("c")}
	expect("after a change of the provider", 1, 6, false)

	// Old listings do not pile up.
	now = now.Add(2 * discoveryStale)
	provider.UpdatedAt = now
	expect("much later", 1, 7, false)

	if len(llm.discovered) != 1 {
		t.Errorf("%d listings kept, expected the last one alone", len(llm.discovered))
	}
}
