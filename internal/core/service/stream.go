package service

import (
	"context"
	"fmt"
	"sort"
	"strings"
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

// ProviderRetryDelay is the wait before the one retry of a refused request.
var ProviderRetryDelay = 2 * time.Second

// ProviderFailureMessage says why a turn stopped on an error of the
// provider, with what the provider answered: the logs do not outlive a
// deployment, the turn does.
func ProviderFailureMessage(err error) string {
	if errors.Is(err, ErrStreamIdle) {
		return fmt.Sprintf("Le fournisseur du modèle n'a rien envoyé pendant %v : le tour est arrêté. Vous pouvez renvoyer votre message.", StreamIdleTimeout)
	}

	message := "Le fournisseur du modèle a renvoyé une erreur. Vous pouvez renvoyer votre message."

	var httpErr *llm.HTTPError
	if errors.As(err, &httpErr) {
		detail := strings.Join(strings.Fields(httpErr.Body), " ")
		if len(detail) > 300 {
			detail = strings.ToValidUTF8(detail[:300], "") + "…"
		}

		message += fmt.Sprintf(" (HTTP %d", httpErr.StatusCode)
		if detail != "" {
			message += " : " + detail
		}

		message += ")"
	}

	return message
}
