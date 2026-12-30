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

// The last result of the turn stays whole even when the step is blocked for
// it, a picture of a trimmed result goes with it, an older turn is never
// touched and a short result is not lengthened by replacing it.
func TestTrimTurnKeepsTheLastResultAndOlderTurns(t *testing.T) {
	big := strings.Repeat("donnée ", 6000)

	// The last result alone is too large: nothing is trimmed, it stays
	// whole and the view is still too big: the step is blocked as before.
	alone := []model.Message{
		{Role: model.RoleUser, TurnID: "current", Content: "lis"},
		{Role: model.RoleAssistant, TurnID: "current", Content: "je lis", ToolCalls: []model.ToolCallRecord{{ID: "c1", Name: "shell_exec"}}},
		{Role: model.RoleTool, TurnID: "current", Content: big},
	}
	plan := contextPlan{system: "sys", budget: 1000, turnID: "current"}
	view := plan.view("", alone)
	if viewTokens(view) <= plan.budget {
		t.Fatalf("a last result too large should keep the step blocked")
	}
	if got := view[len(view)-1].Content; got != big {
		t.Errorf("the last result was trimmed: %.80q", got)
	}

	// With vision, a trimmed result loses its picture only on the view,
	// the stored message keeps it, and an older turn is never trimmed.
	older := strings.Repeat("ancien ", 4000)
	messages := []model.Message{
		{Role: model.RoleUser, TurnID: "old", Content: "avant"},
		{Role: model.RoleTool, TurnID: "old", Content: older},
		{Role: model.RoleUser, TurnID: "current", Content: "lis"},
		{Role: model.RoleAssistant, TurnID: "current", Content: "je lis", ToolCalls: []model.ToolCallRecord{
			{ID: "c1", Name: "shell_exec"}, {ID: "c2", Name: "shell_exec"},
		}},
		{Role: model.RoleTool, TurnID: "current", Content: big + "a", Images: []model.ImageRef{{Path: "shot.png", SHA256: "x", MediaType: "image/png"}}},
		{Role: model.RoleTool, TurnID: "current", Content: big + "b", Images: []model.ImageRef{{Path: "shot2.png", SHA256: "y", MediaType: "image/png"}}},
	}
	plan = contextPlan{system: "sys", budget: 21000, turnID: "current", vision: true}
	view = plan.view("", messages)
	if viewTokens(view) > plan.budget {
		t.Fatalf("the view was not trimmed: %d tokens for a budget of %d", viewTokens(view), plan.budget)
	}
	if view[2].Content != older {
		t.Errorf("a result of an older turn was trimmed")
	}
	if view[5].Content != trimmedToolResult {
		t.Errorf("the oldest result was not trimmed: %.80q", view[5].Content)
	}
	if len(view[5].Images) != 0 {
		t.Errorf("the picture of the trimmed result was not left out: %d", len(view[5].Images))
	}
	if len(messages[4].Images) != 1 {
		t.Errorf("the stored result lost its picture")
	}
	if len(view[6].Images) != 1 {
		t.Errorf("the picture of the last result was not kept")
	}

	// A result shorter than the line that replaces it is left alone.
	short := contextPlan{system: "sys", budget: 1, turnID: "current"}
	messages = []model.Message{
		{Role: model.RoleUser, TurnID: "current", Content: "x"},
		{Role: model.RoleTool, TurnID: "current", Content: "ok"},
		{Role: model.RoleTool, TurnID: "current", Content: "ok2"},
	}
	view = short.view("", messages)
	if view[2].Content != "ok" {
		t.Errorf("a short result was replaced by a longer line: %q", view[2].Content)
	}
}
