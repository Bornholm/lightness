// Package chat defines the conversation as lightness stores and exchanges
// it, and its conversion to what genai sends to a provider.
package chat

import (
	"github.com/bornholm/genai/llm"
)

// Role of a message.
type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
	RoleSystem    Role = "system"
)

// ToolCall is a call the model asks for. Arguments is the JSON text the
// model produced, kept verbatim.
type ToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// Message is one entry of a conversation.
type Message struct {
	Role    Role   `json:"role"`
	Content string `json:"content"`
	// ToolCalls is set on assistant messages.
	ToolCalls []ToolCall `json:"tool_calls,omitempty"`
	// ToolCallID is set on tool messages: the call this result answers.
	ToolCallID string `json:"tool_call_id,omitempty"`
	// Images are the pictures a tool result shows, sent to a model that
	// accepts images.
	Images []Image `json:"-"`
}

// Image is a picture a tool result shows: its path in the workspace, the
// digest of its version, and its content in base64 once loaded.
type Image struct {
	Path      string
	SHA256    string
	MediaType string
	Data      string
}

// imageTokens is what a picture is counted for in the budget of a request:
// providers count a few hundred to a couple of thousand tokens.
const imageTokens = 1500

// ToolSpec describes a tool to the model. The relay never executes it.
type ToolSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

// ToLLM converts messages to genai messages.
func ToLLM(messages []Message) []llm.Message {
	converted := make([]llm.Message, 0, len(messages))

	for _, m := range messages {
		switch {
		case m.Role == RoleTool:
			var attachments []llm.Attachment

			for _, image := range m.Images {
				if image.Data == "" {
					continue
				}

				if attachment, err := llm.NewImageAttachment(image.MediaType, image.Data, false); err == nil {
					attachments = append(attachments, attachment)
				}
			}

			converted = append(converted, llm.NewToolMessage(m.ToolCallID, llm.NewToolResult(m.Content, attachments...)))
		case m.Role == RoleAssistant && len(m.ToolCalls) > 0:
			calls := make([]llm.ToolCall, 0, len(m.ToolCalls))
			for _, call := range m.ToolCalls {
				calls = append(calls, llm.NewToolCall(call.ID, call.Name, call.Arguments))
			}
			converted = append(converted, llm.NewToolCallsMessageWithContent(m.Content, calls...))
		case m.Role == RoleSystem:
			converted = append(converted, llm.NewMessage(llm.RoleSystem, m.Content))
		case m.Role == RoleAssistant:
			converted = append(converted, llm.NewMessage(llm.RoleAssistant, m.Content))
		default:
			converted = append(converted, llm.NewMessage(llm.RoleUser, m.Content))
		}
	}

	return converted
}

// ToTools converts tool descriptions to genai descriptors without an
// implementation: tools run in the browser or in a server plugin, never in
// the relay.
func ToTools(specs []ToolSpec) []llm.Tool {
	tools := make([]llm.Tool, 0, len(specs))

	for _, spec := range specs {
		parameters := spec.Parameters
		if parameters == nil {
			parameters = map[string]any{"type": "object", "properties": map[string]any{}}
		}

		tools = append(tools, llm.NewFuncTool(spec.Name, spec.Description, parameters, nil))
	}

	return tools
}

// EstimateTokens approximates the token count of a text. Providers do not
// share a tokenizer; four bytes per token overestimates slightly for French
// and code, which is the safe side for a context budget.
func EstimateTokens(text string) int {
	return (len(text) + 3) / 4
}

// MessageTokens approximates the tokens a message costs in a request.
func MessageTokens(m Message) int {
	total := 4 + EstimateTokens(m.Content) + len(m.Images)*imageTokens
	for _, call := range m.ToolCalls {
		total += 4 + EstimateTokens(call.Name) + EstimateTokens(call.Arguments)
	}

	return total
}
