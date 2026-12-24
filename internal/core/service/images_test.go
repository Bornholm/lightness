package service

import (
	"strings"
	"testing"

	"github.com/bornholm/lightness/internal/core/chat"
	"github.com/bornholm/lightness/internal/core/model"
)

// The pictures count in the budget as the model gets them: none for a
// model without vision, the latest MaxViewImages for one that sees them.
func TestCutPointCountsTheImagesSent(t *testing.T) {
	var messages []model.Message
	for range 10 {
		messages = append(messages, model.Message{
			Role: model.RoleUser, TurnID: "old", Content: "capture",
			Images: []model.ImageRef{{Path: "shot.png", SHA256: "x", MediaType: "image/png"}},
		})
	}

	// Without vision, each picture is a line of its message.
	blind := chat.MessageTokens(chat.Message{Content: "capture" + imageNote("shot.png", false, 0)})

	if cut := cutPoint(messages, "current", 10*blind, false); cut != 0 {
		t.Errorf("without vision, the messages were not counted as sent: the cut is at %d", cut)
	}

	if cut := cutPoint(messages, "current", 10*blind-1, false); cut == 0 {
		t.Errorf("without vision, the lines that replace the pictures were not counted")
	}

	// With vision, the four latest pictures cost their tokens, the older
	// ones a line each.
	seen := chat.MessageTokens(chat.Message{Content: "capture", Images: []chat.Image{{}}})
	older := chat.MessageTokens(chat.Message{Content: "capture" + imageNote("shot.png", true, MaxViewImages)})

	if cut := cutPoint(messages, "current", 4*seen+6*older, true); cut != 0 {
		t.Errorf("with vision, the messages were not counted as sent: the cut is at %d", cut)
	}

	if cut := cutPoint(messages, "current", 4*seen+6*older-1, true); cut == 0 {
		t.Errorf("with vision, the latest pictures were not counted")
	}
}

// A turn alone larger than the context keeps its latest tool results whole
// and replaces the oldest ones with a line, instead of blocking the step.
func TestTrimTurnLeavesTheLatestResults(t *testing.T) {
	big := strings.Repeat("donnée ", 6000)

	var messages []model.Message
	for i := range 6 {
		messages = append(messages,
			model.Message{Role: model.RoleAssistant, TurnID: "current", Content: "je cherche", ToolCalls: []model.ToolCallRecord{{ID: "c" + string(rune('a'+i)), Name: "library_search"}}},
			model.Message{Role: model.RoleTool, TurnID: "current", Content: big + string(rune('a'+i))},
		)
	}

	plan := contextPlan{system: "sys", budget: 50000, turnID: "current"}

	view := plan.view("", messages)
	if viewTokens(view) > plan.budget {
		t.Fatalf("the view was not trimmed: %d tokens for a budget of %d", viewTokens(view), plan.budget)
	}

	// The latest tool result is sent whole, the older ones are noted.
	if got := view[len(view)-1].Content; got != big+"f" {
		t.Errorf("the latest result was altered: %.80q", got)
	}

	cut := 0
	for _, m := range view {
		if m.Role == chat.RoleTool && m.Content == trimmedToolResult {
			cut++
		}
	}
	if cut == 0 || cut >= 6 {
		t.Errorf("expected some results trimmed and the latest kept, got %d trimmed of 6", cut)
	}

	// The stored history is never altered.
	if messages[1].Content != big+"a" {
		t.Errorf("the stored history was altered")
	}

	// A question too large to send stays blocked: nothing can be cut.
	question := contextPlan{system: "sys", budget: 1000, turnID: "current"}
	blocked := question.view("", []model.Message{{Role: model.RoleUser, TurnID: "current", Content: big}})
	if viewTokens(blocked) <= question.budget {
		t.Errorf("an oversized question should not fit")
	}
}
