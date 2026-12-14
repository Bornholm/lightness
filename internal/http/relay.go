package http

import (
	"log/slog"
	"net/http"

	"github.com/bornholm/lightness/internal/core/chat"
	"github.com/bornholm/lightness/internal/core/service"
)

// maxCompletionRequest bounds the body of a direct completion request.
const maxCompletionRequest = 8 << 20

type completionRequest struct {
	Model    string          `json:"model"`
	Messages []chat.Message  `json:"messages"`
	Tools    []chat.ToolSpec `json:"tools"`
}

// handleCompletion relays one completion. The model is checked against the
// policies on every call, whatever catalog the browser was shown earlier.
//
// Errors raised before the first byte are plain JSON with a status code.
// Once the stream is open, a failure is an "error" event.
func (s *Server) handleCompletion(w http.ResponseWriter, r *http.Request) {
	var req completionRequest
	if err := DecodeJSON(w, r, maxCompletionRequest, &req); err != nil {
		s.WriteError(w, r, err)

		return
	}

	// This relay is not tied to a workspace, so no template restriction
	// applies: it is bounded by what the role allows, which a template can
	// only narrow inside its own workspaces. The turns of a workspace go
	// through Conversations.Step, which applies the restriction.
	//
	// Without a workspace, the conversation a provider may ask to be named
	// is the one of the user with this relay.
	principal := PrincipalFrom(r.Context())

	resolved, err := s.LLM.Resolve(service.InConversation(r.Context(), "relay\x00"+principal.User.ID), principal, req.Model, nil)
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	sse := NewSSE(w)
	if sse == nil {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)

		return
	}

	completion, err := service.Stream(r.Context(), resolved, req.Messages, req.Tools, func(delta service.Delta) {
		_ = sse.Send("delta", delta)
	})
	if err != nil {
		if r.Context().Err() == nil {
			slog.WarnContext(r.Context(), "completion failed",
				slog.String("provider", resolved.Provider.ID), slog.String("model", resolved.Model.ID), slog.String("error", err.Error()))
			_ = sse.Send("error", UpstreamError(err))
		}

		return
	}

	_ = sse.Send("done", map[string]any{
		"message":     completion.Message,
		"usage":       completion.Usage,
		"model_id":    resolved.Model.ID,
		"provider_id": resolved.Provider.ID,
	})
}
