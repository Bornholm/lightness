package service

import (
	"context"
	"sort"
	"strings"

	"github.com/bornholm/genai/llm"
	"github.com/bornholm/lightness/internal/core/chat"
	"github.com/pkg/errors"
)

// Delta is a piece of a streamed completion.
type Delta struct {
	Content string `json:"content,omitempty"`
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

	for chunk := range stream {
		tracker.Update(chunk)

		if err := chunk.Error(); err != nil {
			return nil, errors.WithStack(err)
		}

		if chunk.IsComplete() {
			break
		}

		delta := chunk.Delta()
		if delta == nil {
			continue
		}

		if text := delta.Content(); text != "" {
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
