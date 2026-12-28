package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bornholm/genai/llm"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/policy"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

// ModelNotAllowedError means the requested model is not usable by the
// principal: forbidden, disabled, removed or unknown. The user has to pick
// another one; the relay never picks for them.
type ModelNotAllowedError struct {
	ModelID  string
	Decision model.Decision
	// Objects name what keeps the workspace to other models.
	Objects []string
}

func (e *ModelNotAllowedError) Error() string {
	return "model not allowed: " + string(e.Decision.Reason)
}

// ReauthRequiredError means the user must link their account to the provider
// again before the relay can call it.
type ReauthRequiredError struct {
	ProviderID string
}

func (e *ReauthRequiredError) Error() string {
	return "reauthentication required for provider " + e.ProviderID
}

// DecisionUnavailable is the reason given for a model that policies allow
// but that is disabled or gone.
const DecisionUnavailable model.DecisionReason = "unavailable"

// DecisionObjects is the reason given for a model that may not read an object
// the conversation uses.
const DecisionObjects model.DecisionReason = "objects"

// LLM exposes the model catalog and opens authorized completions.
type LLM struct {
	Store   port.LLMStore
	Secrets port.SecretResolver
	Tokens  port.UserTokens
	Clients port.LLMClientFactory
	// Discovery lists the models of the providers that discover them. A
	// nil value makes these providers offer nothing.
	Discovery port.ModelDiscovery
	Now       func() time.Time

	mu         sync.Mutex
	discovered map[string]*discovery
	// listing holds, by key, the end of the listing under way: one at a
	// time per provider and credential.
	listing map[string]chan struct{}
	// background counts the listings under way, for the tests.
	background sync.WaitGroup
}

const (
	// discoveryFresh is how long a listing is served without asking again.
	discoveryFresh = 5 * time.Minute
	// discoveryStale is how long a listing still serves when the provider
	// no longer answers. The provider decides at each call anyway.
	discoveryStale = time.Hour
	// discoveryRetry spaces the attempts on a provider that fails.
	discoveryRetry = 30 * time.Second
)

// discoveryWait is how long a page waits for a provider of which nothing is
// kept yet. A listing kept is served at once, and the provider asked again
// behind it: a page never waits for a provider that knows its models.
var discoveryWait = 2 * time.Second

// ErrDiscoveryPending tells that a provider is still listing its models:
// they come with a later page.
var ErrDiscoveryPending = errors.New("the provider is still listing its models")

// discovery is what a provider listed for one credential.
type discovery struct {
	models  []model.LLMModel
	listed  time.Time
	failed  time.Time
	failure error
}

func (l *LLM) now() time.Time {
	if l.Now != nil {
		return l.Now()
	}

	return time.Now()
}

// credential obtains what authenticates the principal to the provider.
func (l *LLM) credential(ctx context.Context, principal *Principal, p *model.LLMProvider) (string, error) {
	switch p.AuthMode {
	case model.AuthAPIKey:
		credential, err := l.Secrets.Resolve(ctx, p.SecretRef)

		return credential, errors.WithStack(err)
	case model.AuthUserToken:
		credential, err := l.Tokens.AccessToken(ctx, principal.User.ID, p)
		if errors.Is(err, port.ErrReauthRequired) {
			return "", errors.WithStack(&ReauthRequiredError{ProviderID: p.ID})
		}

		return credential, errors.WithStack(err)
	default:
		return "", errors.Errorf("provider %q has an unknown authentication mode", p.Name)
	}
}

// Discovered returns the models a discovering provider lists for the
// principal: with the instance key the same list for everybody, with a user
// token the list of that user. A listing is kept a few minutes. It returns
// a ReauthRequiredError when the user has to link their account first.
func (l *LLM) Discovered(ctx context.Context, principal *Principal, p *model.LLMProvider) ([]model.LLMModel, error) {
	if !p.DiscoverModels || l.Discovery == nil {
		return nil, nil
	}

	// The credential comes first, on every call: a user who unlinked their
	// account stops seeing the list at once.
	credential, err := l.credential(ctx, principal, p)
	if err != nil {
		return nil, err
	}

	key := discoveryKey(principal, p)

	now := l.now()

	l.mu.Lock()
	entry := l.discovered[key]

	if entry == nil || now.Sub(entry.listed) >= discoveryFresh && now.Sub(entry.failed) >= discoveryRetry {
		l.list(ctx, key, p, credential)
	}

	done := l.listing[key]
	l.mu.Unlock()

	// What is kept serves at once, the listing under way or not.
	if models, ok, err := entry.serves(now); ok {
		return models, err
	}

	if done != nil {
		timer := time.NewTimer(discoveryWait)
		defer timer.Stop()

		select {
		case <-done:
		case <-timer.C:
		case <-ctx.Done():
		}
	}

	l.mu.Lock()
	entry = l.discovered[key]
	l.mu.Unlock()

	if models, ok, err := entry.serves(l.now()); ok {
		return models, err
	}

	return nil, errors.WithStack(ErrDiscoveryPending)
}

// discoveryKey names what a listing is kept under. A saved provider gets a
// new key, since its address or its mode may have changed; with a user
// token each user has their own.
func discoveryKey(principal *Principal, p *model.LLMProvider) string {
	key := p.ID + "\x00" + p.UpdatedAt.Format(time.RFC3339Nano) + "\x00"
	if p.AuthMode == model.AuthUserToken {
		key += principal.User.ID
	}

	return key
}

// Probe asks a provider for its models now, as the principal would, to
// tell whether its address and its credential work. A provider that
// discovers its models keeps the answer, as a listing would.
func (l *LLM) Probe(ctx context.Context, principal *Principal, p *model.LLMProvider) ([]model.DiscoveredModel, error) {
	if l.Discovery == nil {
		return nil, errors.WithStack(ErrDiscoveryPending)
	}

	credential, err := l.credential(ctx, principal, p)
	if err != nil {
		return nil, err
	}

	listed, err := l.Discovery.Discover(ctx, p, credential)

	if p.DiscoverModels {
		l.settle(discoveryKey(principal, p), p, listed, err)
	}

	if err != nil {
		return nil, normalizeListing(p, err)
	}

	return listed, nil
}

// normalizeListing turns the refusal of a user token into the request to
// link one's account again, the one thing the user can do about it.
func normalizeListing(p *model.LLMProvider, err error) error {
	if errors.Is(err, port.ErrDiscoveryRefused) && p.AuthMode == model.AuthUserToken {
		return errors.WithStack(&ReauthRequiredError{ProviderID: p.ID})
	}

	return errors.WithStack(err)
}

// Failure returns why the last listing of a provider failed, as the
// principal would see it, without asking the provider: nil when it
// succeeded, when it was never asked, or when a listing kept from before
// still serves.
func (l *LLM) Failure(principal *Principal, p *model.LLMProvider) error {
	_, err := l.Cached(principal, p)

	return err
}

// Cached returns what the last listing of a provider kept for the
// principal, without asking the provider: the models while they serve, or
// why the listing failed. Both are empty when it was never asked.
func (l *LLM) Cached(principal *Principal, p *model.LLMProvider) ([]model.LLMModel, error) {
	if !p.DiscoverModels {
		return nil, nil
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	models, _, err := l.discovered[discoveryKey(principal, p)].serves(l.now())

	return models, err
}

// serves returns what a listing kept gives a page: the models listed less
// than discoveryStale ago, or the failure of the last attempt. ok is false
// when it gives nothing yet.
func (d *discovery) serves(now time.Time) ([]model.LLMModel, bool, error) {
	switch {
	case d == nil:
		return nil, false, nil
	case d.models != nil && now.Sub(d.listed) < discoveryStale:
		return d.models, true, nil
	case d.failure != nil:
		return nil, true, d.failure
	default:
		return nil, false, nil
	}
}

// list asks the provider for its models in the background, unless a
// listing of key is under way. The caller holds l.mu.
func (l *LLM) list(ctx context.Context, key string, p *model.LLMProvider, credential string) {
	if _, running := l.listing[key]; running {
		return
	}

	if l.listing == nil {
		l.listing = map[string]chan struct{}{}
	}

	done := make(chan struct{})
	l.listing[key] = done
	provider := *p

	// The listing outlives the page that started it: the adapter bounds
	// it.
	ctx = context.WithoutCancel(ctx)

	l.background.Add(1)

	go func() {
		defer l.background.Done()

		listed, err := l.Discovery.Discover(ctx, &provider, credential)
		l.settle(key, &provider, listed, err)

		l.mu.Lock()
		delete(l.listing, key)
		l.mu.Unlock()
		close(done)
	}()
}

// settle keeps what a listing gave.
func (l *LLM) settle(key string, p *model.LLMProvider, listed []model.DiscoveredModel, err error) {
	// A provider that refuses the token of a user sends them back to the
	// linking of their account, the one thing they can do about it.
	if err != nil {
		err = normalizeListing(p, err)
	}

	now := l.now()

	l.mu.Lock()
	defer l.mu.Unlock()

	entry := l.discovered[key]
	next := &discovery{listed: now}

	switch {
	case err == nil:
		next.models = make([]model.LLMModel, 0, len(listed))
		for _, d := range listed {
			next.models = append(next.models, sized(p, d))
		}
	case entry != nil && entry.models != nil && now.Sub(entry.listed) < discoveryStale && !refused(err):
		next = &discovery{models: entry.models, listed: entry.listed, failed: now}
	default:
		next = &discovery{failed: now, failure: err}
	}

	if l.discovered == nil {
		l.discovered = map[string]*discovery{}
	}

	for k, e := range l.discovered {
		if now.Sub(e.listed) >= discoveryStale && now.Sub(e.failed) >= discoveryRetry {
			delete(l.discovered, k)
		}
	}

	l.discovered[key] = next
}

// refused reports whether the provider answered and said no, as opposed to
// not answering: a refusal drops the listing kept so far.
func refused(err error) bool {
	var reauth *ReauthRequiredError

	return errors.Is(err, port.ErrDiscoveryRefused) || errors.As(err, &reauth)
}

// discoveredBy reports whether the identifier names a model the provider
// discovers, as opposed to a row of the catalog.
func discoveredBy(p *model.LLMProvider, modelID string) bool {
	return p.DiscoverModels && strings.HasPrefix(modelID, p.ID+model.DiscoveredSeparator)
}

// sized turns a listed model into a model of the catalog, with the windows
// of the provider where the listing gives none or gives nonsense.
func sized(p *model.LLMProvider, d model.DiscoveredModel) model.LLMModel {
	window := d.ContextWindow
	if window <= 0 {
		window = p.DefaultContextWindow
	}

	output := d.MaxOutputTokens
	if output <= 0 {
		output = p.DefaultMaxOutputTokens
	}

	if output >= window {
		output = window / 4
	}

	label := d.Label
	if label == "" {
		label = d.Name
	}

	return model.LLMModel{
		ID: model.DiscoveredID(p.ID, d.Name), ProviderID: p.ID, Name: d.Name, Label: label,
		ContextWindow: window, MaxOutputTokens: output, Vision: p.DiscoveredVision, Enabled: true,
	}
}

// Catalog returns the models the principal may pick, and only those.
func (l *LLM) Catalog(ctx context.Context, principal *Principal, restriction policy.Restriction) ([]model.CatalogEntry, error) {
	models, err := l.Store.ListModels(ctx)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	providers, err := l.Store.ListProviders(ctx)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	byID := make(map[string]model.LLMProvider, len(providers))
	for _, p := range providers {
		byID[p.ID] = p
	}

	linked, err := l.Store.ListUserTokenProviders(ctx, principal.User.ID)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	// The models providers discover come after those of the catalog.
	for _, p := range providers {
		if !p.Enabled || !p.DiscoverModels {
			continue
		}

		listed, err := l.Discovered(ctx, principal, &p)

		var reauth *ReauthRequiredError

		switch {
		case errors.Is(err, ErrDiscoveryPending):
			// Its models come with a later page.
			slog.DebugContext(ctx, "a provider is still listing its models", slog.String("provider", p.ID))

			continue
		case errors.As(err, &reauth):
			// Nothing can be listed before the user links their account:
			// this entry is how they get to do it.
			listed = []model.LLMModel{{
				ID: model.DiscoveredID(p.ID, model.DiscoveredLink), ProviderID: p.ID,
				Label: "Relier mon compte pour voir les modèles", Enabled: true,
			}}
		case err != nil:
			// A provider that does not answer hides its models. It must
			// not take the rest of the catalog down with it.
			slog.WarnContext(ctx, "could not discover the models of a provider", slog.String("provider", p.ID), slog.Any("error", err))

			continue
		}

		models = append(models, listed...)
	}

	entries := make([]model.CatalogEntry, 0, len(models))
	for _, m := range models {
		p, ok := byID[m.ProviderID]
		if !ok || !p.Enabled || !m.Enabled {
			continue
		}

		if !principal.Policies.Evaluate(model.ResourceModel, m.ID, restriction).Allowed {
			continue
		}

		label := m.Label
		if label == "" {
			label = m.Name
		}

		entries = append(entries, model.CatalogEntry{
			ModelID:       m.ID,
			Label:         label,
			ProviderID:    p.ID,
			ProviderName:  p.Name,
			AuthMode:      p.AuthMode,
			Vision:        m.Vision,
			Linked:        p.AuthMode != model.AuthUserToken || slices.Contains(linked, p.ID),
			Discovered:    discoveredBy(&p, m.ID),
			ContextWindow: m.ContextWindow,
		})
	}

	return entries, nil
}

// Resolved is a model the principal is cleared to call right now, with the
// client to call it.
type Resolved struct {
	Model    *model.LLMModel
	Provider *model.LLMProvider
	Client   llm.ChatCompletionStreamingClient
}

// InConversation names the conversation of a workspace in the context of
// the calls to a provider. The provider gets a digest: it can tell two
// conversations apart, and learns no identifier of the instance.
func InConversation(ctx context.Context, workspaceID string) context.Context {
	sum := sha256.Sum256([]byte("lightness conversation\x00" + workspaceID))

	return port.WithConversation(ctx, hex.EncodeToString(sum[:16]))
}

// Resolve checks the principal may use the model, obtains the credential and
// builds the client. It is called before every send, so a policy published
// in the middle of a conversation applies to the next turn.
//
// There is no fallback of any kind: a refused model is not replaced by
// another, and a missing user token is not replaced by an instance key.
func (l *LLM) Resolve(ctx context.Context, principal *Principal, modelID string, restriction policy.Restriction) (*Resolved, error) {
	decision := principal.Policies.Evaluate(model.ResourceModel, modelID, restriction)
	if !decision.Allowed {
		return nil, errors.WithStack(&ModelNotAllowedError{ModelID: modelID, Decision: decision})
	}

	unavailable := &ModelNotAllowedError{ModelID: modelID, Decision: model.Decision{Reason: DecisionUnavailable}}

	m, p, err := l.find(ctx, modelID)
	if errors.Is(err, port.ErrNotFound) {
		return nil, errors.WithStack(unavailable)
	}
	if err != nil {
		return nil, err
	}

	if !m.Enabled || !p.Enabled {
		return nil, errors.WithStack(unavailable)
	}

	credential, err := l.credential(ctx, principal, p)
	if err != nil {
		return nil, err
	}

	// A discovered model exists as long as the provider lists it for this
	// principal. The listing also gives its windows.
	if discoveredBy(p, modelID) {
		listed, err := l.Discovered(ctx, principal, p)
		if err != nil {
			return nil, err
		}

		index := slices.IndexFunc(listed, func(candidate model.LLMModel) bool { return candidate.ID == modelID })
		if index < 0 {
			return nil, errors.WithStack(unavailable)
		}

		m = &listed[index]
	}

	client, err := l.Clients.Client(ctx, p, m, credential)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	return &Resolved{Model: m, Provider: p, Client: client}, nil
}

// find loads a model and its provider. A model of the catalog is a row. A
// discovered model is named after its provider, and only its provider can
// tell whether it exists: find returns it without its windows.
func (l *LLM) find(ctx context.Context, modelID string) (*model.LLMModel, *model.LLMProvider, error) {
	m, err := l.Store.GetModel(ctx, modelID)

	switch {
	case err == nil:
		p, err := l.Store.GetProvider(ctx, m.ProviderID)

		return m, p, errors.WithStack(err)
	case !errors.Is(err, port.ErrNotFound):
		return nil, nil, errors.WithStack(err)
	}

	providerID, name, ok := strings.Cut(modelID, model.DiscoveredSeparator)
	if !ok || providerID == "" || name == "" {
		return nil, nil, errors.WithStack(port.ErrNotFound)
	}

	p, err := l.Store.GetProvider(ctx, providerID)
	if err != nil {
		return nil, nil, errors.WithStack(err)
	}

	if !p.DiscoverModels {
		return nil, nil, errors.WithStack(port.ErrNotFound)
	}

	return &model.LLMModel{ID: modelID, ProviderID: p.ID, Name: name, Vision: p.DiscoveredVision, Enabled: true}, p, nil
}

// Available reports whether a model exists and works for the principal,
// policies aside.
func (l *LLM) Available(ctx context.Context, principal *Principal, modelID string) (bool, error) {
	m, p, err := l.find(ctx, modelID)
	if errors.Is(err, port.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	if !m.Enabled || !p.Enabled {
		return false, nil
	}

	if !discoveredBy(p, modelID) {
		return true, nil
	}

	listed, err := l.Discovered(ctx, principal, p)

	var reauth *ReauthRequiredError
	if errors.As(err, &reauth) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	return slices.ContainsFunc(listed, func(candidate model.LLMModel) bool { return candidate.ID == modelID }), nil
}
