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

	one := chat.MessageTokens(chat.Message{Content: "capture"})

	if cut := cutPoint(messages, "current", 10*one, false); cut != 0 {
		t.Errorf("without vision, the pictures were counted: the cut is at %d", cut)
	}

	// With vision, the four latest pictures cost their tokens: they leave
	// no room for the older messages.
	withImages := chat.MessageTokens(chat.Message{Content: "capture", Images: []chat.Image{{}}})
	if cut := cutPoint(messages, "current", 4*withImages+6*one, true); cut != 0 {
		t.Errorf("with vision, more than the latest pictures were counted: the cut is at %d", cut)
	}

	if cut := cutPoint(messages, "current", 4*withImages+6*one-1, true); cut == 0 {
		t.Errorf("with vision, the latest pictures were not counted")
	}
}
