package service

import (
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
