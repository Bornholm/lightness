package service

import (
	"context"
	"slices"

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

// LLM exposes the model catalog and opens authorized completions.
type LLM struct {
	Store   port.LLMStore
	Secrets port.SecretResolver
	Tokens  port.UserTokens
	Clients port.LLMClientFactory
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
			Linked:        p.AuthMode != model.AuthUserToken || slices.Contains(linked, p.ID),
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

	m, err := l.Store.GetModel(ctx, modelID)
	if errors.Is(err, port.ErrNotFound) {
		return nil, errors.WithStack(unavailable)
	}
	if err != nil {
		return nil, errors.WithStack(err)
	}

	p, err := l.Store.GetProvider(ctx, m.ProviderID)
	if errors.Is(err, port.ErrNotFound) {
		return nil, errors.WithStack(unavailable)
	}
	if err != nil {
		return nil, errors.WithStack(err)
	}

	if !m.Enabled || !p.Enabled {
		return nil, errors.WithStack(unavailable)
	}

	var credential string

	switch p.AuthMode {
	case model.AuthAPIKey:
		credential, err = l.Secrets.Resolve(ctx, p.SecretRef)
		if err != nil {
			return nil, errors.WithStack(err)
		}
	case model.AuthUserToken:
		credential, err = l.Tokens.AccessToken(ctx, principal.User.ID, p)
		if errors.Is(err, port.ErrReauthRequired) {
			return nil, errors.WithStack(&ReauthRequiredError{ProviderID: p.ID})
		}
		if err != nil {
			return nil, errors.WithStack(err)
		}
	default:
		return nil, errors.Errorf("provider %q has an unknown authentication mode", p.Name)
	}

	client, err := l.Clients.Client(ctx, p, m, credential)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	return &Resolved{Model: m, Provider: p, Client: client}, nil
}
