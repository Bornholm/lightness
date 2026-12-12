package service

import (
	"bytes"
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/errors"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/schema"
)

const (
	maxInteractionSchemaBytes = 64 << 10
	maxInteractionAnswerBytes = 256 << 10
)

// directResult is the result of a call the server answers itself.
type directResult struct {
	Content string
	Status  model.ToolStatus
}

// newInteraction turns a call of the model into a stored request. The
// error, if any, is written for the model: it is the result of the call.
func newInteraction(principal *Principal, turn *model.Turn, tool Tool, call model.ToolCallRecord, assistantSeq int, now time.Time) (*model.Interaction, error) {
	arguments := []byte(call.Arguments)
	if len(bytes.TrimSpace(arguments)) == 0 {
		arguments = []byte("{}")
	}

	if err := schema.ValidateMap(tool.Spec.Parameters, arguments); err != nil {
		return nil, errors.New("the arguments do not match the parameters of the tool (" + reason(err) + ")")
	}

	interaction := &model.Interaction{
		ID:          resultID(turn.ID, assistantSeq, call.ID),
		WorkspaceID: turn.WorkspaceID, TurnID: turn.ID, CallID: call.ID, OwnerID: principal.User.ID,
		Extension: tool.Extension, Tool: tool.Spec.Name, RendererVersion: tool.version,
		Blocking: tool.Blocking, Request: arguments, Status: model.InteractionShown, CreatedAt: now,
	}

	if !tool.Blocking {
		return interaction, nil
	}

	answer, err := responseSchema(tool.contributed, arguments)
	if err != nil {
		return nil, err
	}

	interaction.Schema, interaction.Status = answer, model.InteractionPending

	return interaction, nil
}

// reason is what a schema error says, with the place it points at: the
// model and the user both need to know which field is wrong.
func reason(err error) string {
	return strings.TrimSuffix(err.Error(), ": "+schema.ErrInvalid.Error())
}

// responseSchema computes what an answer must match, from the declaration
// of the tool and the arguments of this call.
func responseSchema(tool *model.ExtensionTool, arguments []byte) (json.RawMessage, error) {
	var args any
	if err := json.Unmarshal(arguments, &args); err != nil {
		return nil, errors.New("the arguments are not JSON")
	}

	var resolved any

	if tool.ResponseSchemaFrom != "" {
		found := collect(args, strings.Split(strings.TrimPrefix(tool.ResponseSchemaFrom, "/"), "/"))
		if len(found) != 1 {
			return nil, errors.New("the argument " + tool.ResponseSchemaFrom + " must hold the schema of the answer")
		}

		resolved = found[0]
	} else {
		resolved = bind(tool.ResponseSchema, args)
	}

	raw, err := json.Marshal(resolved)
	if err != nil || len(raw) > maxInteractionSchemaBytes {
		return nil, errors.New("the schema of the answer is too large")
	}

	if _, object := resolved.(map[string]any); !object {
		return nil, errors.New("the schema of the answer must be an object")
	}

	if err := schema.Check(raw); err != nil {
		return nil, errors.New("the schema of the answer is not a valid JSON Schema (" + reason(err) + ")")
	}

	return raw, nil
}

// bind replaces every {"$args": "/a/*/b"} of a schema by the values found
// at that place in the arguments.
func bind(node, args any) any {
	switch value := node.(type) {
	case map[string]any:
		if pointer, ok := value["$args"].(string); ok && len(value) == 1 {
			found := collect(args, strings.Split(strings.TrimPrefix(pointer, "/"), "/"))
			if found == nil {
				found = []any{}
			}

			return found
		}

		bound := make(map[string]any, len(value))
		for key, child := range value {
			bound[key] = bind(child, args)
		}

		return bound
	case []any:
		bound := make([]any, len(value))
		for i, child := range value {
			bound[i] = bind(child, args)
		}

		return bound
	default:
		return node
	}
}

// collect follows a path in a decoded JSON value. A "*" step visits every
// element of an array.
func collect(node any, steps []string) []any {
	if len(steps) == 0 || (len(steps) == 1 && steps[0] == "") {
		return []any{node}
	}

	step, rest := steps[0], steps[1:]

	switch value := node.(type) {
	case map[string]any:
		child, ok := value[step]
		if !ok {
			return nil
		}

		return collect(child, rest)
	case []any:
		if step == "*" {
			var all []any
			for _, child := range value {
				all = append(all, collect(child, rest)...)
			}

			return all
		}

		index, err := strconv.Atoi(step)
		if err != nil || index < 0 || index >= len(value) {
			return nil
		}

		return collect(value[index], rest)
	default:
		return nil
	}
}

// InteractionOutcome is a closed interaction and what closing it recorded.
type InteractionOutcome struct {
	Interaction *model.Interaction
	Message     *model.Message
	Turn        *model.Turn
	// Replayed is true when the interaction was closed the same way
	// already: nothing was recorded this time.
	Replayed bool
}

// AnswerInteraction records the answer of the user to a request. A valid
// answer counts once and lets the turn run again. An invalid one changes
// nothing. Sending the same answer again returns the first outcome.
func (c *Conversations) AnswerInteraction(ctx context.Context, principal *Principal, workspaceID, interactionID, holder string, response json.RawMessage) (*InteractionOutcome, error) {
	if len(response) > maxInteractionAnswerBytes {
		return nil, errors.WithStack(&TurnError{Code: InvalidResponse, Message: "Cette réponse est trop volumineuse."})
	}

	var compact bytes.Buffer
	if err := json.Compact(&compact, response); err != nil {
		return nil, errors.WithStack(&TurnError{Code: InvalidResponse, Message: "Cette réponse n'est pas lisible."})
	}

	return c.closeInteraction(ctx, principal, workspaceID, interactionID, holder, model.InteractionAnswered, compact.Bytes())
}

// CancelInteraction closes a request without an answer. The turn runs again
// and the model is told the user declined.
func (c *Conversations) CancelInteraction(ctx context.Context, principal *Principal, workspaceID, interactionID, holder string) (*InteractionOutcome, error) {
	return c.closeInteraction(ctx, principal, workspaceID, interactionID, holder, model.InteractionCancelled, nil)
}

func (c *Conversations) closeInteraction(ctx context.Context, principal *Principal, workspaceID, interactionID, holder string, to model.InteractionStatus, response []byte) (*InteractionOutcome, error) {
	if _, err := c.Workspaces.Get(ctx, principal, workspaceID); err != nil {
		return nil, err
	}

	closed := &TurnError{Code: InteractionClosed, Message: "Cette demande a déjà reçu une réponse ou a été annulée."}

	// Two tries: the second one is for whoever lost the race against the
	// same answer sent twice, and finds the interaction closed.
	for range 2 {
		interaction, err := c.Store.GetInteraction(ctx, workspaceID, interactionID)
		if err != nil {
			return nil, errors.WithStack(err)
		}

		if interaction.OwnerID != principal.User.ID {
			return nil, errors.WithStack(port.ErrNotFound)
		}

		turn, err := c.Store.GetTurn(ctx, workspaceID, interaction.TurnID)
		if err != nil {
			return nil, errors.WithStack(err)
		}

		if interaction.Status != model.InteractionPending {
			if interaction.Status != to || !sameJSON(interaction.Response, response) {
				return nil, errors.WithStack(closed)
			}

			message, err := c.Store.GetMessage(ctx, interaction.ID)
			if err != nil {
				return nil, errors.WithStack(err)
			}

			return &InteractionOutcome{Interaction: interaction, Message: message, Turn: turn, Replayed: true}, nil
		}

		if !turn.Status.Open() {
			return nil, errors.WithStack(closed)
		}

		now := c.now()
		result := &model.Message{
			ID: interaction.ID, WorkspaceID: workspaceID, TurnID: turn.ID, Role: model.RoleTool,
			ToolCallID: interaction.CallID, ToolName: interaction.Tool, CreatedAt: now,
		}

		if to == model.InteractionAnswered {
			if err := schema.Validate(interaction.Schema, response); err != nil {
				return nil, errors.WithStack(&TurnError{Code: InvalidResponse, Message: "Cette réponse ne correspond pas à ce qui est demandé (" + reason(err) + ")."})
			}

			result.Content, result.ToolStatus = string(response), model.ToolOK
			interaction.Response = response
		} else {
			result.Content, result.ToolStatus = "The user closed this request without answering.", model.ToolInterrupted
		}

		interaction.Status, interaction.ClosedAt = to, &now

		err = c.Store.CloseInteraction(ctx, interaction, result, holder)
		if errors.Is(err, port.ErrConflict) {
			continue
		}

		if err != nil {
			return nil, errors.WithStack(err)
		}

		if turn, err = c.Store.GetTurn(ctx, workspaceID, turn.ID); err != nil {
			return nil, errors.WithStack(err)
		}

		return &InteractionOutcome{Interaction: interaction, Message: result, Turn: turn}, nil
	}

	return nil, errors.WithStack(closed)
}

// sameJSON compares two JSON values, whatever the order of their keys.
func sameJSON(a, b []byte) bool {
	if empty(a) || empty(b) {
		return empty(a) && empty(b)
	}

	var left, right any
	if json.Unmarshal(a, &left) != nil || json.Unmarshal(b, &right) != nil {
		return false
	}

	x, _ := json.Marshal(left)
	y, _ := json.Marshal(right)

	return bytes.Equal(x, y)
}

func empty(raw []byte) bool {
	trimmed := bytes.TrimSpace(raw)

	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}
