package http

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"time"

	"github.com/pkg/errors"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/service"
)

func (s *Server) mountConversation() {
	s.mux.Handle("GET /api/workspaces/{id}/session", s.Authenticated(s.handleSession))
	s.mux.Handle("PUT /api/workspaces/{id}/agent-state", s.Authenticated(s.handleAgentState))
	s.mux.Handle("POST /api/workspaces/{id}/turns", s.Authenticated(s.handleTurnStart))
	s.mux.Handle("POST /api/workspaces/{id}/reset", s.Authenticated(s.handleReset))
	s.mux.Handle("GET /api/workspaces/{id}/objects", s.Authenticated(s.handleWorkspaceObjects))
	s.mux.Handle("PUT /api/workspaces/{id}/objects/{object}", s.Authenticated(s.handleWorkspaceObjectChoice))
	s.mux.Handle("GET /api/workspaces/{id}/commands", s.Authenticated(s.handleCommandList))
	s.mux.Handle("POST /api/workspaces/{id}/commands/{name}", s.Authenticated(s.handleCommandRun))
	s.mux.Handle("POST /api/workspaces/{id}/compact", s.Authenticated(s.handleCompact))
	s.mux.Handle("POST /api/workspaces/{id}/turns/{turn}/steps", s.Authenticated(s.handleTurnStep))
	s.mux.Handle("POST /api/workspaces/{id}/turns/{turn}/tool-results", s.Authenticated(s.handleToolResult))
	s.mux.Handle("POST /api/workspaces/{id}/turns/{turn}/tool-calls/{call}/invoke", s.Authenticated(s.handleToolInvoke))
	s.mux.Handle("POST /api/workspaces/{id}/turns/{turn}/tool-calls/{call}/decline", s.Authenticated(s.handleToolDecline))
	s.mux.Handle("POST /api/workspaces/{id}/turns/{turn}/stop", s.Authenticated(s.handleTurnStop))
}

type messageJSON struct {
	ID         string                 `json:"id"`
	Seq        int                    `json:"seq"`
	TurnID     string                 `json:"turn_id"`
	Role       string                 `json:"role"`
	Content    string                 `json:"content"`
	Command    string                 `json:"command,omitempty"`
	ToolCalls  []model.ToolCallRecord `json:"tool_calls,omitempty"`
	ToolCallID string                 `json:"tool_call_id,omitempty"`
	ToolName   string                 `json:"tool_name,omitempty"`
	ToolStatus model.ToolStatus       `json:"tool_status,omitempty"`
	CreatedAt  string                 `json:"created_at"`
}

func toMessageJSON(m *model.Message) messageJSON {
	return messageJSON{
		ID: m.ID, Seq: m.Seq, TurnID: m.TurnID, Role: m.Role, Content: m.Content, Command: m.Command, ToolCalls: m.ToolCalls,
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

	s.withModuleCollections(r, view)

	messages := make([]messageJSON, 0, len(view.Messages))
	for i := range view.Messages {
		messages = append(messages, toMessageJSON(&view.Messages[i]))
	}

	interactions := make([]interactionJSON, 0, len(view.Interactions))
	for i := range view.Interactions {
		interactions = append(interactions, toInteractionJSON(&view.Interactions[i]))
	}

	// The whole conversation is in this answer, the results of the tools
	// included: hundreds of kilobytes of text, which a phone waits for.
	writeJSONGzip(w, r, http.StatusOK, map[string]any{
		"workspace": s.describeWorkspace(r.Context(), view.Workspace),
		"manifest":  view.Manifest,
		"messages":  messages,
		"turn":      toTurnJSON(view.Turn),
		"state":     map[string]any{"reads": view.State.Reads, "cwd": view.State.Dir},
		"tools":     view.Tools,
		"sandbox":   view.Sandbox,
		"models":    view.Models,
		"objects":   toObjectsJSON(view.ObjectsView),
		"skills":    view.Skills,
		"limits":    view.Limits,

		"extensions":      view.Extensions,
		"interactions":    interactions,
		"shell_commands":  view.ShellCommands,
		"shell_modules":   view.ShellModules,
		"shell_tools":     shellToolsURL(),
		"mcp_connections": view.Connections,
		"marks":           toMarksJSON(view.Marks),
		"commands":        commandsJSON(view.Commands),
		"starters":        s.starters(r, view),
		"sharing":         s.sharing(r, view.Workspace),
	})
}

// commandsJSON is never null, for the tab.
func commandsJSON(commands []service.CommandEntry) []service.CommandEntry {
	if commands == nil {
		return []service.CommandEntry{}
	}

	return commands
}

type markJSON struct {
	AfterSeq int    `json:"after_seq"`
	Kind     string `json:"kind"`
	At       string `json:"at"`
}

func toMarkJSON(mark service.Mark) markJSON {
	return markJSON{AfterSeq: mark.AfterSeq, Kind: mark.Kind, At: mark.At.UTC().Format("2006-01-02T15:04:05Z")}
}

func toMarksJSON(marks []service.Mark) []markJSON {
	out := make([]markJSON, 0, len(marks))
	for _, mark := range marks {
		out = append(out, toMarkJSON(mark))
	}

	return out
}

// handleCommandList lists the commands the server expands.
func (s *Server) handleCommandList(w http.ResponseWriter, r *http.Request) {
	commands, err := s.Conversations.Commands(r.Context(), PrincipalFrom(r.Context()), r.PathValue("id"))
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	WriteJSON(w, http.StatusOK, map[string]any{"commands": commandsJSON(commands)})
}

// handleCommandRun runs a command of a plugin whose answer is for the user.
func (s *Server) handleCommandRun(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Args string `json:"args"`
	}
	if err := DecodeJSON(w, r, 1<<20, &req); err != nil {
		s.WriteError(w, r, err)

		return
	}

	notice, err := s.Conversations.RunCommand(r.Context(), PrincipalFrom(r.Context()), r.PathValue("id"), r.PathValue("name"), req.Args)
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	WriteJSON(w, http.StatusOK, map[string]any{"notice": notice})
}

// handleReset makes the agent forget the conversation: /reset.
func (s *Server) handleReset(w http.ResponseWriter, r *http.Request) {
	mark, err := s.Conversations.Reset(r.Context(), PrincipalFrom(r.Context()), r.PathValue("id"))
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	WriteJSON(w, http.StatusOK, map[string]any{"mark": toMarkJSON(*mark)})
}

// handleCompact summarizes the conversation now: /compact.
func (s *Server) handleCompact(w http.ResponseWriter, r *http.Request) {
	mark, err := s.Conversations.Compact(r.Context(), PrincipalFrom(r.Context()), r.PathValue("id"))
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	WriteJSON(w, http.StatusOK, map[string]any{"mark": toMarkJSON(*mark)})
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
		// Command asks to read Content as "/name arguments".
		Command bool `json:"command"`
		// Rewind replaces the user message of this sequence number, and
		// removes all that follows it, before the turn starts.
		Rewind int `json:"rewind"`
	}
	if err := DecodeJSON(w, r, 1<<20, &req); err != nil {
		s.WriteError(w, r, err)

		return
	}

	turn, message, err := s.Conversations.StartTurn(r.Context(), PrincipalFrom(r.Context()), r.PathValue("id"), req.Holder, req.Content, req.Command, req.Rewind)
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	WriteJSON(w, http.StatusCreated, map[string]any{"turn": toTurnJSON(turn), "message": toMessageJSON(message)})
}

// handleTurnStep streams one step. A refusal before the model answered is a
// plain JSON error with its status; once text has been sent, a failure is an
// "error" event carrying the same body.
// StepHeartbeat is how often a step that has nothing to send writes a
// comment on its stream. A proxy gives up on an answer that stays silent
// too long, 60 seconds for the nginx of Dokku, and a model may think longer
// than that before its first word, or wait between two retries. The first
// one opens the stream, and so does a notice of a retry of the provider: a
// step that fails before either keeps its HTTP status, and one that fails
// after them answers 200 with an error event.
var StepHeartbeat = 15 * time.Second

func (s *Server) handleTurnStep(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Holder string `json:"holder"`
		// After is the number of the last answer of the turn the page has.
		After *int `json:"after"`
	}
	if r.ContentLength != 0 {
		if err := DecodeJSON(w, r, 1<<10, &req); err != nil {
			s.WriteError(w, r, err)

			return
		}
	}

	var (
		sse *SSE
		// mu orders the writes of the step and those of the heartbeat.
		mu sync.Mutex
	)

	open := func() bool {
		if sse == nil {
			sse = NewSSE(w)
		}

		return sse != nil
	}

	stop := make(chan struct{})
	stopped := make(chan struct{})

	go func() {
		defer close(stopped)

		ticker := time.NewTicker(StepHeartbeat)
		defer ticker.Stop()

		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				mu.Lock()
				if open() {
					_ = sse.Comment("keepalive")
				}
				mu.Unlock()
			}
		}
	}()

	result, err := s.Conversations.Step(r.Context(), PrincipalFrom(r.Context()), service.StepRequest{
		WorkspaceID: r.PathValue("id"), TurnID: r.PathValue("turn"), Holder: req.Holder, After: req.After,
	}, func(delta service.Delta) {
		mu.Lock()
		defer mu.Unlock()

		if open() {
			_ = sse.Send("delta", delta)
		}
	})

	// From here on, only this goroutine writes.
	close(stop)
	<-stopped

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

	// Whatever happens below, the server knows whether the page has it.
	defer result.Handed(false)

	if !open() {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)

		return
	}

	failed := false
	send := func(event string, data any) { failed = sse.Send(event, data) != nil || failed }

	send("message", toMessageJSON(result.Message))

	for i := range result.Refused {
		send("message", toMessageJSON(&result.Refused[i]))
	}

	for i := range result.Interactions {
		send("interaction", toInteractionJSON(&result.Interactions[i]))
	}

	send("done", map[string]any{"turn": toTurnJSON(result.Turn)})

	// The page may have left while the end was written to it.
	result.Handed(!failed && r.Context().Err() == nil)
}

func (s *Server) writeOutcome(w http.ResponseWriter, r *http.Request, outcome *service.ToolOutcome, err error) {
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	body := map[string]any{"message": toMessageJSON(outcome.Message), "replayed": outcome.Replayed}
	if len(outcome.Files) > 0 {
		// The bytes are base64 in JSON: the tab writes them through the
		// mutation layer if the user keeps the file.
		body["files"] = outcome.Files
	}

	WriteJSON(w, http.StatusOK, body)
}

func (s *Server) handleToolResult(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ToolCallID string           `json:"tool_call_id"`
		Content    string           `json:"content"`
		Status     model.ToolStatus `json:"status"`
		// Images are paths of pictures of the workspace the result shows.
		Images []string `json:"images"`
	}
	if err := DecodeJSON(w, r, 4<<20, &req); err != nil {
		s.WriteError(w, r, err)

		return
	}

	outcome, err := s.Conversations.PostToolResult(r.Context(), PrincipalFrom(r.Context()), r.PathValue("id"), r.PathValue("turn"), req.ToolCallID, req.Content, req.Status, req.Images)
	s.writeOutcome(w, r, outcome, err)
}

func (s *Server) handleToolInvoke(w http.ResponseWriter, r *http.Request) {
	principal := PrincipalFrom(r.Context())
	started := s.Access.Clock()

	var req struct {
		// Confirmed says the user agreed to an action that needs it.
		Confirmed bool `json:"confirmed"`
	}

	if r.ContentLength != 0 {
		if err := DecodeJSON(w, r, 1<<10, &req); err != nil {
			s.WriteError(w, r, err)

			return
		}
	}

	outcome, err := s.Conversations.InvokeServerTool(r.Context(), principal, r.PathValue("id"), r.PathValue("turn"), r.PathValue("call"), req.Confirmed)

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
		entry.CorrelationID = outcome.Correlation
	}

	var turnErr *service.TurnError
	if errors.As(err, &turnErr) && turnErr.Code == service.ConfirmationRequired {
		entry.Decision, entry.Status = "confirmation_required", "pending"
	}

	if req.Confirmed && err == nil {
		entry.Decision = "confirmed"
	}

	if outcome == nil || !outcome.Replayed {
		// The request may be gone: the trace is written anyway.
		_ = s.Audit.AppendAudit(context.WithoutCancel(r.Context()), entry)
	}

	s.writeOutcome(w, r, outcome, err)
}

func (s *Server) handleToolDecline(w http.ResponseWriter, r *http.Request) {
	principal := PrincipalFrom(r.Context())

	outcome, err := s.Conversations.DeclineServerTool(r.Context(), principal, r.PathValue("id"), r.PathValue("turn"), r.PathValue("call"))
	if err == nil && !outcome.Replayed {
		_ = s.Audit.AppendAudit(r.Context(), &model.AuditEntry{
			Actor: principal.User.ID, WorkspaceID: r.PathValue("id"), Action: "tool.invoke", Target: outcome.Message.ToolName,
			Decision: "declined", Status: "refused", StartedAt: s.Access.Clock(),
		})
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
