package testkit

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// LLMCall is a request the fake provider received.
type LLMCall struct {
	Authorization string
	Model         string
	Body          map[string]any
	// Header is every header of the request.
	Header http.Header
}

// Reply is what the fake provider answers to one request.
type Reply struct {
	Content string
	// ToolCalls are emitted after the content.
	ToolCalls []ReplyToolCall
	// Status, when set, makes the provider fail with this HTTP status.
	Status int
	// ErrorCode is the code of the error, sent with Status, or in a stream
	// that has begun without it.
	ErrorCode string
	// RedirectTo, when set, makes the provider redirect there.
	RedirectTo string
	// Reasoning is streamed first, as reasoning_content.
	Reasoning string
	// Stall keeps the stream silent this long after its first chunk.
	Stall time.Duration
}

type ReplyToolCall struct {
	ID        string
	Name      string
	Arguments string
}

// LLM is an OpenAI-compatible provider that streams scripted replies and
// records what it received.
type LLM struct {
	Server *httptest.Server

	mu      sync.Mutex
	calls   []LLMCall
	replies []Reply
	// Default is answered when the script is exhausted.
	Default Reply
	// Respond, when set, answers the requests the script does not cover,
	// from what they hold. It makes a provider a person can talk to.
	Respond func(call LLMCall) Reply
	// Models answers the listing of the models, from the Authorization
	// header it received: a status and, for 200, the cards. Without it the
	// provider has no listing.
	Models func(authorization string) (int, []map[string]any)

	listings []string
}

// NewLLM starts a fake provider, stopped when the test ends.
func NewLLM(t *testing.T) *LLM {
	t.Helper()

	fake := &LLM{Default: Reply{Content: "ok"}}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/chat/completions", fake.completions)
	mux.HandleFunc("GET /v1/models", fake.models)

	fake.Server = httptest.NewServer(mux)
	t.Cleanup(fake.Server.Close)

	return fake
}

// BaseURL is what to configure as the provider base URL.
func (l *LLM) BaseURL() string { return l.Server.URL + "/v1" }

// Script queues replies, answered in order.
func (l *LLM) Script(replies ...Reply) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.replies = append(l.replies, replies...)
}

// Calls returns the requests received so far.
func (l *LLM) Calls() []LLMCall {
	l.mu.Lock()
	defer l.mu.Unlock()

	return append([]LLMCall(nil), l.calls...)
}

// Listings returns the Authorization header of each listing of the models.
func (l *LLM) Listings() []string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return append([]string(nil), l.listings...)
}

func (l *LLM) models(w http.ResponseWriter, r *http.Request) {
	authorization := r.Header.Get("Authorization")

	l.mu.Lock()
	l.listings = append(l.listings, authorization)
	answer := l.Models
	l.mu.Unlock()

	if answer == nil {
		http.NotFound(w, r)

		return
	}

	status, cards := answer(authorization)
	if status != http.StatusOK {
		http.Error(w, "refused", status)

		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": cards})
}

func (l *LLM) completions(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)

	var body map[string]any
	_ = json.Unmarshal(raw, &body)

	model, _ := body["model"].(string)

	l.mu.Lock()
	l.calls = append(l.calls, LLMCall{Authorization: r.Header.Get("Authorization"), Model: model, Body: body, Header: r.Header.Clone()})

	reply := l.Default

	switch {
	case len(l.replies) > 0:
		reply, l.replies = l.replies[0], l.replies[1:]
	case l.Respond != nil:
		reply = l.Respond(l.calls[len(l.calls)-1])
	}
	l.mu.Unlock()

	if reply.RedirectTo != "" {
		http.Redirect(w, r, reply.RedirectTo, http.StatusTemporaryRedirect)

		return
	}

	if reply.Status != 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(reply.Status)
		_, _ = fmt.Fprintf(w, `{"error":{"message":"scripted failure","type":"test","code":%q}}`, reply.ErrorCode)

		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	flusher, _ := w.(http.Flusher)

	if reply.ErrorCode != "" {
		_, _ = fmt.Fprintf(w, "data: {\"error\":{\"message\":\"scripted failure\",\"code\":%q}}\n\n", reply.ErrorCode)

		return
	}

	send := func(delta map[string]any, finish any) {
		chunk := map[string]any{
			"id": "chatcmpl-test", "object": "chat.completion.chunk", "created": 1, "model": model,
			"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}},
		}
		encoded, _ := json.Marshal(chunk)
		_, _ = fmt.Fprintf(w, "data: %s\n\n", encoded)
		if flusher != nil {
			flusher.Flush()
		}
	}

	send(map[string]any{"role": "assistant", "content": ""}, nil)

	if reply.Reasoning != "" {
		send(map[string]any{"reasoning_content": reply.Reasoning}, nil)
	}

	if reply.Stall > 0 {
		select {
		case <-time.After(reply.Stall):
		case <-r.Context().Done():
			return
		}
	}

	// Two chunks, so a test sees real streaming.
	if reply.Content != "" {
		// Cut between two characters, never inside one.
		runes := []rune(reply.Content)
		half := len(runes) / 2

		for _, part := range []string{string(runes[:half]), string(runes[half:])} {
			if part != "" {
				send(map[string]any{"content": part}, nil)
			}
		}
	}

	for index, call := range reply.ToolCalls {
		send(map[string]any{"tool_calls": []any{map[string]any{
			"index": index, "id": call.ID, "type": "function",
			"function": map[string]any{"name": call.Name, "arguments": call.Arguments},
		}}}, nil)
	}

	finish := "stop"
	if len(reply.ToolCalls) > 0 {
		finish = "tool_calls"
	}
	send(map[string]any{}, finish)

	usage, _ := json.Marshal(map[string]any{
		"id": "chatcmpl-test", "object": "chat.completion.chunk", "created": 1, "model": model, "choices": []any{},
		"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
	})
	_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", usage)
}
