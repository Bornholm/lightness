package http

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/service"
)

func (s *Server) mountConversation() {
	s.mux.Handle("GET /api/workspaces/{id}/session", s.Authenticated(s.handleSession))
	s.mux.Handle("PUT /api/workspaces/{id}/agent-state", s.Authenticated(s.handleAgentState))
	s.mux.Handle("POST /api/workspaces/{id}/turns", s.Authenticated(s.handleTurnStart))
	s.mux.Handle("POST /api/workspaces/{id}/turns/{turn}/steps", s.Authenticated(s.handleTurnStep))
	s.mux.Handle("POST /api/workspaces/{id}/turns/{turn}/tool-results", s.Authenticated(s.handleToolResult))
	s.mux.Handle("POST /api/workspaces/{id}/turns/{turn}/tool-calls/{call}/invoke", s.Authenticated(s.handleToolInvoke))
	s.mux.Handle("POST /api/workspaces/{id}/turns/{turn}/stop", s.Authenticated(s.handleTurnStop))
}

type messageJSON struct {
	ID         string                 `json:"id"`
	Seq        int                    `json:"seq"`
	TurnID     string                 `json:"turn_id"`
	Role       string                 `json:"role"`
	Content    string                 `json:"content"`
	ToolCalls  []model.ToolCallRecord `json:"tool_calls,omitempty"`
	ToolCallID string                 `json:"tool_call_id,omitempty"`
	ToolName   string                 `json:"tool_name,omitempty"`
	ToolStatus model.ToolStatus       `json:"tool_status,omitempty"`
	CreatedAt  string                 `json:"created_at"`
}

func toMessageJSON(m *model.Message) messageJSON {
	return messageJSON{
		ID: m.ID, Seq: m.Seq, TurnID: m.TurnID, Role: m.Role, Content: m.Content, ToolCalls: m.ToolCalls,
		ToolCallID: m.ToolCallID, ToolName: m.ToolName, ToolStatus: m.ToolStatus,
		CreatedAt: m.CreatedAt.UTC().Format("2006-01-02T15:04:05Z"),
	}
}

type turnJSON struct {
	ID         string           `json:"id"`
	Number     int              `json:"number"`
	Status     model.TurnStatus `json:"status"`
	ModelID    string           `json:"model_id"`
	ProviderID string           `json:"provider_id"`
	Error      string           `json:"error,omitempty"`
}

func toTurnJSON(t *model.Turn) *turnJSON {
	if t == nil {
		return nil
	}

	return &turnJSON{ID: t.ID, Number: t.Number, Status: t.Status, ModelID: t.ModelID, ProviderID: t.ProviderID, Error: t.Error}
}

func (s *Server) handleSession(w http.ResponseWriter, r *http.Request) {
	view, err := s.Conversations.Session(r.Context(), PrincipalFrom(r.Context()), r.PathValue("id"), r.URL.Query().Get("holder"))
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	messages := make([]messageJSON, 0, len(view.Messages))
	for i := range view.Messages {
		messages = append(messages, toMessageJSON(&view.Messages[i]))
	}

	WriteJSON(w, http.StatusOK, map[string]any{
		"workspace": toWorkspaceJSON(view.Workspace),
		"manifest":  view.Manifest,
		"messages":  messages,
		"turn":      toTurnJSON(view.Turn),
		"state":     map[string]any{"reads": view.State.Reads, "cwd": view.State.Dir},
		"tools":     view.Tools,
		"sandbox":   view.Sandbox,
		"models":    view.Models,
		"skills":    view.Skills,
		"limits":    view.Limits,
	})
}

func (s *Server) handleAgentState(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Reads map[string]string `json:"reads"`
		Dir   string            `json:"cwd"`
	}
	if err := DecodeJSON(w, r, 8<<20, &req); err != nil {
		s.WriteError(w, r, err)

		return
	}

	if err := s.Conversations.SaveAgentState(r.Context(), PrincipalFrom(r.Context()), r.PathValue("id"), req.Reads, req.Dir); err != nil {
		s.WriteError(w, r, err)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleTurnStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Content string `json:"content"`
		Holder  string `json:"holder"`
	}
	if err := DecodeJSON(w, r, 1<<20, &req); err != nil {
		s.WriteError(w, r, err)

		return
	}

	turn, message, err := s.Conversations.StartTurn(r.Context(), PrincipalFrom(r.Context()), r.PathValue("id"), req.Holder, req.Content)
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	WriteJSON(w, http.StatusCreated, map[string]any{"turn": toTurnJSON(turn), "message": toMessageJSON(message)})
}

// handleTurnStep streams one step. A refusal before the model answered is a
// plain JSON error with its status; once text has been sent, a failure is an
// "error" event carrying the same body.
func (s *Server) handleTurnStep(w http.ResponseWriter, r *http.Request) {
	var sse *SSE

	open := func() bool {
		if sse == nil {
			sse = NewSSE(w)
		}

		return sse != nil
	}

	result, err := s.Conversations.Step(r.Context(), PrincipalFrom(r.Context()), r.PathValue("id"), r.PathValue("turn"), func(delta service.Delta) {
		if open() {
			_ = sse.Send("delta", delta)
		}
	})
	if err != nil {
		if r.Context().Err() != nil {
			return
		}

		if sse == nil {
			s.WriteError(w, r, err)

			return
		}

		// Reuse the mapping of WriteError for the body of the event.
		recorder := httptest.NewRecorder()
		s.WriteError(recorder, r, err)
		_ = sse.Send("error", json.RawMessage(recorder.Body.Bytes()))

		return
	}

	if !open() {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)

		return
	}

	_ = sse.Send("message", toMessageJSON(result.Message))

	for i := range result.Refused {
		_ = sse.Send("message", toMessageJSON(&result.Refused[i]))
	}

	_ = sse.Send("done", map[string]any{"turn": toTurnJSON(result.Turn)})
}

func (s *Server) writeOutcome(w http.ResponseWriter, r *http.Request, outcome *service.ToolOutcome, err error) {
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	WriteJSON(w, http.StatusOK, map[string]any{"message": toMessageJSON(outcome.Message), "replayed": outcome.Replayed})
}

func (s *Server) handleToolResult(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ToolCallID string           `json:"tool_call_id"`
		Content    string           `json:"content"`
		Status     model.ToolStatus `json:"status"`
	}
	if err := DecodeJSON(w, r, 4<<20, &req); err != nil {
		s.WriteError(w, r, err)

		return
	}

	outcome, err := s.Conversations.PostToolResult(r.Context(), PrincipalFrom(r.Context()), r.PathValue("id"), r.PathValue("turn"), req.ToolCallID, req.Content, req.Status)
	s.writeOutcome(w, r, outcome, err)
}

func (s *Server) handleToolInvoke(w http.ResponseWriter, r *http.Request) {
	principal := PrincipalFrom(r.Context())
	started := s.Access.Clock()

	outcome, err := s.Conversations.InvokeServerTool(r.Context(), principal, r.PathValue("id"), r.PathValue("turn"), r.PathValue("call"))

	entry := &model.AuditEntry{
		Actor: principal.User.ID, WorkspaceID: r.PathValue("id"), Action: "tool.invoke", Target: r.PathValue("call"),
		Decision: "allowed", Status: "ok", StartedAt: started, DurationMs: s.Access.Clock().Sub(started).Milliseconds(),
	}

	switch {
	case err != nil:
		entry.Status = "failed"
	case outcome.Message.ToolStatus == model.ToolRefused:
		entry.Decision, entry.Status = "refused", "refused"
		entry.Target = outcome.Message.ToolName
	default:
		entry.Target = outcome.Message.ToolName
		entry.Status = string(outcome.Message.ToolStatus)
	}

	if outcome == nil || !outcome.Replayed {
		_ = s.Audit.AppendAudit(r.Context(), entry)
	}

	s.writeOutcome(w, r, outcome, err)
}

func (s *Server) handleTurnStop(w http.ResponseWriter, r *http.Request) {
	turn, err := s.Conversations.Stop(r.Context(), PrincipalFrom(r.Context()), r.PathValue("id"), r.PathValue("turn"))
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	WriteJSON(w, http.StatusOK, map[string]any{"turn": toTurnJSON(turn)})
}
