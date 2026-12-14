package llm

import (
	"context"
	"net/http"
	"net/url"
	"slices"

	"github.com/bornholm/genai/llm"
	"github.com/bornholm/genai/llm/provider"
	"github.com/bornholm/genai/llm/provider/anthropic"
	"github.com/bornholm/genai/llm/provider/gemini"
	"github.com/bornholm/genai/llm/provider/mistral"
	"github.com/bornholm/genai/llm/provider/openai"
	"github.com/bornholm/genai/llm/provider/openrouter"
	"github.com/bornholm/genai/llm/provider/responses"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

// Kinds lists the genai providers an administrator can pick.
var Kinds = []string{
	string(openai.Name),
	string(responses.Name),
	string(mistral.Name),
	string(openrouter.Name),
	string(anthropic.Name),
	string(gemini.Name),
}

// bearerKinds are the providers that read the credential from the
// Authorization header. A user token is a bearer token, so user-token mode
// only makes sense for them.
var bearerKinds = []string{
	string(openai.Name),
	string(responses.Name),
	string(mistral.Name),
	string(openrouter.Name),
}

// SupportsUserToken reports whether a provider kind can run in user-token
// mode.
func SupportsUserToken(kind string) bool {
	return slices.Contains(bearerKinds, kind)
}

// Factory builds one genai client per request. A client is cheap, and a
// per-request client keeps a user's token out of any shared state.
type Factory struct{}

func (Factory) Client(ctx context.Context, p *model.LLMProvider, m *model.LLMModel, credential string) (llm.ChatCompletionStreamingClient, error) {
	base, err := url.Parse(p.BaseURL)
	if err != nil || base.Scheme == "" || base.Host == "" {
		return nil, errors.Errorf("provider %q has an invalid base URL", p.Name)
	}

	if p.AuthMode == model.AuthUserToken && !SupportsUserToken(p.Kind) {
		return nil, errors.Errorf("provider kind %q cannot authenticate with a user token", p.Kind)
	}

	// The conversation is named to a provider that asks for it, and to that
	// one only.
	header, session := "", port.ConversationFrom(ctx)
	if model.ValidSessionHeader(p.SessionHeader) && session != "" {
		header = p.SessionHeader
	}

	common := provider.CommonOptions{
		Model:   m.Name,
		BaseURL: p.BaseURL,
		APIKey:  credential,
		Transport: func(next http.RoundTripper) http.RoundTripper {
			return &originGuard{origin: base, next: &identity{header: header, session: session, next: next}}
		},
	}

	var option provider.OptionFunc

	switch provider.Name(p.Kind) {
	case openai.Name:
		option = provider.WithChatCompletion(openai.Name, openai.Options{CommonOptions: common})
	case responses.Name:
		option = provider.WithChatCompletion(responses.Name, responses.Options{CommonOptions: common})
	case mistral.Name:
		option = provider.WithChatCompletion(mistral.Name, mistral.Options{CommonOptions: common})
	case openrouter.Name:
		option = provider.WithChatCompletion(openrouter.Name, openrouter.Options{CommonOptions: common})
	case gemini.Name:
		option = provider.WithChatCompletion(gemini.Name, gemini.Options{CommonOptions: common})
	case anthropic.Name:
		maxTokens := int64(m.MaxOutputTokens)
		if maxTokens <= 0 {
			maxTokens = 4096
		}
		option = provider.WithChatCompletion(anthropic.Name, anthropic.Options{CommonOptions: common, MaxTokens: maxTokens})
	default:
		return nil, errors.Errorf("unknown provider kind %q", p.Kind)
	}

	client, err := provider.Create(ctx, option)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	return client, nil
}

// UserAgent is how lightness names itself to a provider, in place of the
// name of the HTTP library.
const UserAgent = "lightness/1"

// identity names lightness, and the conversation when the provider asks
// for it, on every request of a client.
type identity struct {
	header  string
	session string
	next    http.RoundTripper
}

func (i *identity) RoundTrip(req *http.Request) (*http.Response, error) {
	// A transport does not change the request it is given.
	req = req.Clone(req.Context())
	req.Header.Set("User-Agent", UserAgent)

	if i.header != "" {
		req.Header.Set(i.header, i.session)
	}

	return i.next.RoundTrip(req)
}

// originGuard refuses any request that leaves the configured origin of the
// provider. An HTTP client follows redirects by sending a new request through
// the same transport, credential included: without this guard a redirect
// would hand the user's token to another host.
type originGuard struct {
	origin *url.URL
	next   http.RoundTripper
}

func (g *originGuard) RoundTrip(req *http.Request) (*http.Response, error) {
	if !sameOrigin(req.URL, g.origin) {
		return nil, errors.Errorf("refusing to send a provider request to another origin (%s)", req.URL.Host)
	}

	return g.next.RoundTrip(req)
}

var _ port.LLMClientFactory = Factory{}
