package service

import (
	"context"
	"sync"
	"sync/atomic"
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

	// expect asks for the models, then lets the listing it started end.
	expect := func(step string, wantModels, wantCalls int, wantErr bool) {
		t.Helper()

		models, err := llm.Discovered(ctx, principal, provider)
		llm.background.Wait()

		if len(models) != wantModels || discovery.calls != wantCalls || (err != nil) != wantErr {
			t.Fatalf("%s: got %d models, %d calls, error %v", step, len(models), discovery.calls, err)
		}
	}

	// Nothing kept yet: the page waits for the first listing.
	expect("first listing", 1, 1, false)

	// A default output that does not fit the window is cut down.
	if models, _ := llm.Discovered(ctx, principal, provider); models[0].ContextWindow != 1000 || models[0].MaxOutputTokens != 250 || models[0].ID != "p1/a" {
		t.Fatalf("unexpected sizing: %+v", models[0])
	}

	now = now.Add(discoveryFresh - time.Second)
	expect("still fresh", 1, 1, false)

	// Past its freshness, the listing kept serves at once and the provider
	// is asked behind it. It is down: the listing kept goes on serving,
	// and the provider is not asked again at once.
	now = now.Add(2 * time.Second)
	expect("stale during an outage", 1, 2, false)
	expect("no retry right away", 1, 2, false)

	now = now.Add(discoveryRetry)
	expect("asked again behind the listing kept", 1, 3, false)
	expect("back up", 2, 3, false)

	// A refusal drops the listing: the provider answered, and said no.
	now = now.Add(discoveryFresh)
	expect("refusal under way", 2, 4, false)
	expect("refused", 0, 4, true)

	// A failure serves at once too, while the provider is asked again.
	now = now.Add(discoveryRetry)
	expect("failure kept", 0, 5, true)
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

// slowDiscovery answers once release is closed, and counts the listings.
type slowDiscovery struct {
	release chan struct{}
	calls   atomic.Int32
}

func (d *slowDiscovery) Discover(context.Context, *model.LLMProvider, string) ([]model.DiscoveredModel, error) {
	d.calls.Add(1)
	<-d.release

	return []model.DiscoveredModel{{Name: "lent"}}, nil
}

// A provider slow to list keeps no page past discoveryWait, and the pages
// that ask meanwhile share one listing.
func TestDiscovered_SlowProvider(t *testing.T) {
	wait := discoveryWait
	discoveryWait = 50 * time.Millisecond

	t.Cleanup(func() { discoveryWait = wait })

	discovery := &slowDiscovery{release: make(chan struct{})}
	llm := &LLM{Secrets: fixedSecret("key"), Discovery: discovery}
	principal := &Principal{User: &model.User{ID: "u1"}}
	provider := &model.LLMProvider{ID: "p1", Kind: "openai", AuthMode: model.AuthAPIKey, Enabled: true, DiscoverModels: true, DefaultContextWindow: 1000}

	var pages sync.WaitGroup

	for range 5 {
		pages.Add(1)

		go func() {
			defer pages.Done()

			started := time.Now()

			models, err := llm.Discovered(context.Background(), principal, provider)
			if !errors.Is(err, ErrDiscoveryPending) || models != nil {
				t.Errorf("got %v, %v while the provider lists", models, err)
			}

			if elapsed := time.Since(started); elapsed > 2*time.Second {
				t.Errorf("a page waited %s", elapsed)
			}
		}()
	}

	pages.Wait()

	close(discovery.release)
	llm.background.Wait()

	if models, err := llm.Discovered(context.Background(), principal, provider); err != nil || len(models) != 1 {
		t.Fatalf("got %v, %v once listed", models, err)
	}

	if calls := discovery.calls.Load(); calls != 1 {
		t.Errorf("the provider was asked %d times", calls)
	}
}

// A page that leaves does not stop the listing it started.
func TestDiscovered_OutlivesThePage(t *testing.T) {
	discovery := &slowDiscovery{release: make(chan struct{})}
	llm := &LLM{Secrets: fixedSecret("key"), Discovery: discovery}
	principal := &Principal{User: &model.User{ID: "u1"}}
	provider := &model.LLMProvider{ID: "p1", Kind: "openai", AuthMode: model.AuthAPIKey, Enabled: true, DiscoverModels: true, DefaultContextWindow: 1000}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := llm.Discovered(ctx, principal, provider); !errors.Is(err, ErrDiscoveryPending) {
		t.Fatalf("got %v", err)
	}

	close(discovery.release)
	llm.background.Wait()

	if models, err := llm.Discovered(context.Background(), principal, provider); err != nil || len(models) != 1 {
		t.Fatalf("got %v, %v", models, err)
	}
}

// fixedToken gives the same access token to everybody.
type fixedToken struct {
	port.UserTokens
	token string
}

func (t fixedToken) AccessToken(context.Context, string, *model.LLMProvider) (string, error) {
	return t.token, nil
}

// A probe refused with a user token asks to link the account again, as a
// listing does, and keeps the same answer for the page.
func TestProbe_RefusedUserToken(t *testing.T) {
	refuse := func() ([]model.DiscoveredModel, error) { return nil, errors.WithStack(port.ErrDiscoveryRefused) }
	llm := &LLM{Tokens: fixedToken{token: "token"}, Discovery: &scriptedDiscovery{steps: []func() ([]model.DiscoveredModel, error){refuse}}}
	principal := &Principal{User: &model.User{ID: "u1"}}
	provider := &model.LLMProvider{ID: "p1", Kind: "openai", AuthMode: model.AuthUserToken, Enabled: true, DiscoverModels: true}

	var reauth *ReauthRequiredError

	if _, err := llm.Probe(context.Background(), principal, provider); !errors.As(err, &reauth) {
		t.Fatalf("the probe gave %v", err)
	}

	if err := llm.Failure(principal, provider); !errors.As(err, &reauth) {
		t.Fatalf("the cache kept %v", err)
	}
}
