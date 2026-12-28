package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/bornholm/genai/llm"
	"github.com/bornholm/lightness/internal/core/chat"
	"github.com/pkg/errors"
)

// Delta is a piece of a streamed completion: text of the answer, text of
// the reasoning of the model, or the progress of a tool call being written.
type Delta struct {
	Content   string `json:"content,omitempty"`
	Reasoning string `json:"reasoning,omitempty"`
	// Tool is the name of the call being written, and ToolChars the size of
	// its arguments so far. Sent at most every toolProgressEvery.
	Tool      string `json:"tool,omitempty"`
	ToolChars int    `json:"tool_chars,omitempty"`
	// Retry says the provider refused the request and when it is tried
	// again.
	Retry *Retry `json:"retry,omitempty"`
}

// Retry is a new attempt at a request the provider refused.
type Retry struct {
	// Attempt counts the retries from 1, out of Of.
	Attempt int `json:"attempt"`
	Of      int `json:"of"`
	// DelayMS is the wait before it.
	DelayMS int64 `json:"delay_ms"`
	// Reason says what the provider answered.
	Reason string `json:"reason"`
}

// StreamIdleTimeout is how long a stream may stay silent before it is given
// up: a provider that keeps the connection open without sending anything
// would otherwise hold the turn forever.
var StreamIdleTimeout = 2 * time.Minute

const toolProgressEvery = 500 * time.Millisecond

// ErrStreamIdle is the error of a stream that stayed silent too long.
var ErrStreamIdle = errors.New("the provider sent nothing for too long")

// Started tells whether a stream sent anything before it failed: a failure
// before anything is safe to retry.
type streamStarted struct{ err error }

func (e *streamStarted) Error() string { return e.err.Error() }
func (e *streamStarted) Unwrap() error { return e.err }

// StartedStreaming tells whether err comes from a stream that had already
// sent part of its answer.
func StartedStreaming(err error) bool {
	var started *streamStarted

	return errors.As(err, &started)
}

// Usage counts the tokens of a completion, as the provider reports them.
type Usage struct {
	PromptTokens     int64 `json:"prompt_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
}

// Completion is a finished assistant message.
type Completion struct {
	Message chat.Message
	Usage   Usage
}

// Stream sends a conversation to a resolved model and returns the assistant
// message. onDelta receives the text as it arrives. Tool calls are only
// returned whole: a half-received call is of no use to anybody.
func Stream(ctx context.Context, resolved *Resolved, messages []chat.Message, tools []chat.ToolSpec, onDelta func(Delta)) (*Completion, error) {
	opts := []llm.ChatCompletionOptionFunc{llm.WithMessages(chat.ToLLM(messages)...)}
	if len(tools) > 0 {
		opts = append(opts, llm.WithTools(chat.ToTools(tools)...), llm.WithToolChoice(llm.ToolChoiceAuto))
	}

	// Cancelling this context is what tells the provider goroutine to stop
	// when the function returns early.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	stream, err := resolved.Client.ChatCompletionStream(ctx, opts...)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	type partial struct {
		id, name string
		args     strings.Builder
	}

	var (
		content strings.Builder
		calls   = map[int]*partial{}
		tracker = llm.NewStreamingUsageTracker()
	)

	idle := time.NewTimer(StreamIdleTimeout)
	defer idle.Stop()

	var (
		sent     bool
		progress time.Time
	)

	fail := func(err error) (*Completion, error) {
		if sent {
			return nil, errors.WithStack(&streamStarted{err: err})
		}

		return nil, errors.WithStack(err)
	}

	for {
		var (
			chunk llm.StreamChunk
			open  bool
		)

		select {
		case chunk, open = <-stream:
		case <-idle.C:
			return fail(ErrStreamIdle)
		case <-ctx.Done():
			return nil, errors.WithStack(ctx.Err())
		}

		if !open {
			break
		}

		idle.Reset(StreamIdleTimeout)
		tracker.Update(chunk)

		if err := chunk.Error(); err != nil {
			return fail(err)
		}

		if chunk.IsComplete() {
			break
		}

		delta := chunk.Delta()
		if delta == nil {
			continue
		}

		if reasoning, ok := delta.(llm.ReasoningStreamDelta); ok && reasoning.Reasoning() != "" {
			sent = true
			if onDelta != nil {
				onDelta(Delta{Reasoning: reasoning.Reasoning()})
			}
		}

		if text := delta.Content(); text != "" {
			sent = true
			content.WriteString(text)
			if onDelta != nil {
				onDelta(Delta{Content: text})
			}
		}

		for _, call := range delta.ToolCalls() {
			p := calls[call.Index()]
			if p == nil {
				p = &partial{}
				calls[call.Index()] = p
			}
			if call.ID() != "" {
				p.id = call.ID()
			}
			if call.Name() != "" {
				p.name = call.Name()
			}
			p.args.WriteString(call.ParametersDelta())
			sent = true

			if onDelta != nil && p.name != "" && time.Since(progress) >= toolProgressEvery {
				progress = time.Now()
				onDelta(Delta{Tool: p.name, ToolChars: p.args.Len()})
			}
		}
	}

	if err := ctx.Err(); err != nil {
		return nil, errors.WithStack(err)
	}

	completion := &Completion{Message: chat.Message{Role: chat.RoleAssistant, Content: content.String()}}

	indexes := make([]int, 0, len(calls))
	for index := range calls {
		indexes = append(indexes, index)
	}
	sort.Ints(indexes)

	for _, index := range indexes {
		p := calls[index]

		arguments := p.args.String()
		if strings.TrimSpace(arguments) == "" {
			arguments = "{}"
		}

		completion.Message.ToolCalls = append(completion.Message.ToolCalls, chat.ToolCall{ID: p.id, Name: p.name, Arguments: arguments})
	}

	if usage := tracker.Usage(); usage != nil {
		completion.Usage = Usage{PromptTokens: usage.PromptTokens(), CompletionTokens: usage.CompletionTokens()}
	}

	return completion, nil
}

// ProviderRetryDelay is the wait before the first retry of a refused
// request. Each next one waits twice as long, give or take a fifth, so
// that the tabs a failure stopped at once do not come back at once.
var ProviderRetryDelay = 2 * time.Second

// ProviderRetries is how many times a refused request is tried again: with
// the delays above, about 30 seconds in all.
const ProviderRetries = 4

// retryDelay is the wait before the retry attempt, counted from 1.
func retryDelay(attempt int) time.Duration {
	delay := ProviderRetryDelay << (attempt - 1)

	return delay + time.Duration((rand.Float64()-0.5)*0.4*float64(delay))
}

// Retryable reports whether a failure of the provider may pass: a refusal
// for a rate limit or an unavailable server, or a connection that broke
// before an answer, which a proxy or a restarted server causes.
func Retryable(err error) bool {
	if errors.Is(err, ErrStreamIdle) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}

	// The tab must not wait half a minute for a limit that lasts longer.
	if LimitReached(err) {
		return false
	}

	// A rate limit or an empty answer the provider reports without an HTTP
	// error, or a status that may pass.
	if llm.IsRetryable(err) {
		return true
	}

	var httpErr *llm.HTTPError
	if errors.As(err, &httpErr) {
		return false
	}

	var netErr net.Error

	return errors.As(err, &netErr) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNREFUSED)
}

// RetryReason says in a few words what the provider answered, for the tab
// to show while it waits.
func RetryReason(err error) string {
	if errors.Is(err, llm.ErrNoMessage) {
		return "le fournisseur a renvoyé une réponse vide"
	}

	var httpErr *llm.HTTPError
	if errors.As(err, &httpErr) {
		if httpErr.StatusCode == 429 {
			return fmt.Sprintf("le fournisseur limite les requêtes (HTTP %d)", httpErr.StatusCode)
		}

		return fmt.Sprintf("le fournisseur est indisponible (HTTP %d)", httpErr.StatusCode)
	}

	if errors.Is(err, llm.ErrRateLimit) {
		return "le fournisseur limite les requêtes"
	}

	return "la connexion au fournisseur a été coupée"
}

// limitCodes are the codes of a spent quota, credit or subscription: those of
// OpenAI, then those of a Xolo gateway. They come with a status 429, like a
// rate limit that passes in a few seconds.
var limitCodes = []string{"insufficient_quota", "quota_exceeded", "plan_exhausted"}

// LimitReached tells whether the provider refuses because the user, or the
// instance, has used up what it grants. Asking again does not help.
func LimitReached(err error) bool {
	if err == nil {
		return false
	}

	var httpErr *llm.HTTPError
	if errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusPaymentRequired {
		return true
	}

	// An error sent in a stream that had begun has no status: the client
	// library puts the object the provider sent at the end of its text.
	body := err.Error()
	if httpErr != nil {
		body = httpErr.Body
	}
	start := strings.IndexByte(body, '{')
	if start < 0 {
		return false
	}

	type detail struct {
		Code any `json:"code"`
		Type any `json:"type"`
	}
	var answer struct {
		detail
		Error detail `json:"error"`
	}
	if json.NewDecoder(strings.NewReader(body[start:])).Decode(&answer) != nil {
		return false
	}

	for _, value := range []any{answer.Code, answer.Type, answer.Error.Code, answer.Error.Type} {
		if code, ok := value.(string); ok && slices.Contains(limitCodes, code) {
			return true
		}
	}

	return false
}

// ProviderFailureMessage says why a turn stopped on an error of the provider,
// what the user can do, and that their workspace has nothing to do with it,
// unless the provider refuses what was sent.
// The turn keeps the HTTP status, which outlives the logs of a deployment; the
// body of the answer stays in the logs, since it may quote the request,
// credentials included.
func ProviderFailureMessage(err error) string {
	const (
		later   = "Réessayez dans un moment, ou choisissez un autre modèle."
		another = "Choisissez un autre modèle, ou prévenez votre administrateur."
	)

	status := 0

	var httpErr *llm.HTTPError
	if errors.As(err, &httpErr) {
		status = httpErr.StatusCode
	}

	var (
		why, advice string
		// refused is set when the request itself may be the reason.
		refused bool
	)

	switch {
	case errors.Is(err, ErrStreamIdle):
		why, advice = fmt.Sprintf("n'a rien envoyé pendant %v : le tour est arrêté", StreamIdleTimeout), later
	case LimitReached(err):
		why, advice = "refuse de répondre : la limite d'usage ou les crédits de l'abonnement sont épuisés", another
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		why, advice = "refuse l'accès : la clé ou le jeton n'est peut-être plus valable, ou ne donne pas droit à ce modèle", another
	case status == http.StatusNotFound:
		why, advice = "ne connaît pas ce modèle", another
	case status == http.StatusRequestEntityTooLarge:
		why, advice, refused = "refuse la requête : elle est trop grande", "Résumez la conversation avec /compact, puis renvoyez votre message.", true
	case status == http.StatusTooManyRequests || errors.Is(err, llm.ErrRateLimit):
		why, advice = "limite les requêtes : il en a reçu trop en peu de temps", later
	case status >= http.StatusInternalServerError:
		why, advice = "est indisponible", later
	case status >= http.StatusBadRequest:
		why, advice, refused = "a refusé la requête", another, true
	case errors.Is(err, llm.ErrNoMessage):
		why, advice = "a renvoyé une réponse vide", later
	case Retryable(err):
		why, advice = "ne répond plus : la connexion a été coupée", later
	default:
		why, advice = "a signalé une erreur au lieu de répondre", later
	}

	if status != 0 {
		why += fmt.Sprintf(" (HTTP %d)", status)
	}

	message := "Le fournisseur du modèle " + why + ". " + advice
	if !refused {
		message += " Votre workspace et vos fichiers ne sont pas en cause."
	}

	return message
}
