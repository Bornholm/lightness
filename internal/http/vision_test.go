package http_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/internal/testkit"
)

// resultWithImages posts the result of a local call that shows pictures of
// the workspace.
func (a *agentApp) resultWithImages(turn, call, content string, images ...string) outcomeOut {
	a.T.Helper()

	status, raw := a.client.Raw(http.MethodPost, "/api/workspaces/"+a.ws+"/turns/"+turn+"/tool-results",
		map[string]any{"tool_call_id": call, "content": content, "status": "ok", "images": images})
	if status != http.StatusOK && status != http.StatusCreated {
		a.T.Fatalf("the result answered %d: %s", status, raw)
	}

	var out outcomeOut
	_ = json.Unmarshal(raw, &out)

	return out
}

// imagesSent returns the data addresses of the pictures of a request, and
// the text of its tool messages.
func imagesSent(messages []map[string]any) ([]string, string) {
	var (
		images []string
		text   strings.Builder
	)

	for _, m := range messages {
		if m["role"] == "tool" {
			if content, ok := m["content"].(string); ok {
				text.WriteString(content + "\n")
			}
		}

		parts, _ := m["content"].([]any)
		for _, part := range parts {
			p, _ := part.(map[string]any)
			if url, _ := p["image_url"].(map[string]any); url != nil {
				images = append(images, url["url"].(string))
			}

			if p["type"] == "text" {
				text.WriteString(p["text"].(string) + "\n")
			}
		}
	}

	return images, text.String()
}

func (a *agentApp) setVision(vision bool) {
	a.T.Helper()

	m, err := a.Store.GetModel(a.T.Context(), a.modelID)
	if err != nil {
		a.T.Fatalf("%+v", err)
	}

	m.Vision = vision
	if err := a.Store.SaveModel(a.T.Context(), m); err != nil {
		a.T.Fatalf("%+v", err)
	}
}

// A tool result that names pictures of the workspace shows them to a model
// that accepts images. The others get the path and a note.
func TestToolResultImages(t *testing.T) {
	a := newAgentApp(t, 64000)
	a.setVision(true)

	png := "\x89PNG\r\n\x1a\nune capture"
	a.publish(map[string]string{"shots/page.png": png, "notes.txt": "texte"})

	a.llm.Script(
		testkit.Reply{ToolCalls: []testkit.ReplyToolCall{call("c1", "shell_exec", `{"script":"capture"}`)}},
		testkit.Reply{Content: "Je vois la page."},
	)

	turn := a.start("Montre-moi la page")
	if out := a.step(turn); out.Status != http.StatusOK {
		t.Fatalf("the first step answered %d", out.Status)
	}

	result := a.resultWithImages(turn, "c1", "Capture faite.", "shots/page.png", "shots/page.png", "missing.png", "notes.txt", "../x.png")
	for _, note := range []string{"missing.png left out: no such file", "notes.txt left out: only PNG", `"../x.png" left out`} {
		if !strings.Contains(result.Message.Content, note) {
			t.Errorf("the result does not say %q: %q", note, result.Message.Content)
		}
	}

	if out := a.step(turn); out.Turn.Status != "done" {
		t.Fatalf("the second step: %+v", out)
	}

	images, _ := imagesSent(a.sent(1))
	want := "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte(png))

	if len(images) != 1 || images[0] != want {
		t.Fatalf("a model that accepts images was sent %v", images)
	}

	// The same history, for a model that does not see images.
	a.setVision(false)
	a.llm.Script(testkit.Reply{Content: "D'accord."})

	if out := a.step(a.start("Et maintenant ?")); out.Turn.Status != "done" {
		t.Fatalf("the third step: %+v", out)
	}

	images, text := imagesSent(a.sent(2))
	if len(images) != 0 || !strings.Contains(text, "image shots/page.png is saved in the workspace; this model does not see images") {
		t.Fatalf("a model without vision was sent %d images and %q", len(images), text)
	}
}

// Only the latest pictures go with a request.
func TestToolResultImagesLatest(t *testing.T) {
	a := newAgentApp(t, 64000)
	a.setVision(true)

	files := map[string]string{}
	for _, name := range []string{"a", "b", "c", "d", "e"} {
		files[name+".png"] = "\x89PNG " + name
	}

	a.publish(files)

	for i, name := range []string{"a", "b", "c", "d", "e"} {
		a.llm.Script(
			testkit.Reply{ToolCalls: []testkit.ReplyToolCall{call("c"+name, "shell_exec", `{}`)}},
			testkit.Reply{Content: "Vu."},
		)

		turn := a.start("Capture " + name)
		a.step(turn)
		a.resultWithImages(turn, "c"+name, "ok", name+".png")

		if out := a.step(turn); out.Turn.Status != "done" {
			t.Fatalf("step %d: %+v", i, out)
		}
	}

	calls := len(a.llm.Calls())
	images, text := imagesSent(a.sent(calls - 1))

	if len(images) != service.MaxViewImages || !strings.Contains(text, "image a.png is no longer shown") {
		t.Fatalf("the last request carried %d images and %q", len(images), text)
	}

	last := "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("\x89PNG e"))
	if images[len(images)-1] != last {
		t.Errorf("the latest picture is not the last sent: %v", images)
	}
}

// A picture taken again at the same path leaves the earlier one readable:
// each result shows the version it named.
func TestToolResultImageRetaken(t *testing.T) {
	a := newAgentApp(t, 64000)
	a.setVision(true)

	for i, version := range []string{"\x89PNG avant", "\x89PNG après"} {
		a.publish(map[string]string{".design/screenshots/page.png": version})
		a.llm.Script(
			testkit.Reply{ToolCalls: []testkit.ReplyToolCall{call(fmt.Sprintf("c%d", i), "shell_exec", `{}`)}},
			testkit.Reply{Content: "Vu."},
		)

		turn := a.start("Capture")
		a.step(turn)
		a.resultWithImages(turn, fmt.Sprintf("c%d", i), "ok", ".design/screenshots/page.png")

		if out := a.step(turn); out.Turn.Status != "done" {
			t.Fatalf("step %d: %+v", i, out)
		}
	}

	images, text := imagesSent(a.sent(len(a.llm.Calls()) - 1))
	want := []string{
		"data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("\x89PNG avant")),
		"data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("\x89PNG après")),
	}

	if len(images) != 2 || images[0] != want[0] || images[1] != want[1] || strings.Contains(text, "could not be read") {
		t.Fatalf("the two versions were not both sent: %d images, %q", len(images), text)
	}
}

// The notes about the pictures survive a result that is cut.
func TestToolResultImageNotesAfterCut(t *testing.T) {
	a := newAgentApp(t, 64000)
	a.llm.Script(testkit.Reply{ToolCalls: []testkit.ReplyToolCall{call("c1", "shell_exec", `{}`)}})

	turn := a.start("Capture")
	a.step(turn)

	result := a.resultWithImages(turn, "c1", strings.Repeat("x", 200<<10), "missing.png")
	if !strings.Contains(result.Message.Content, "[output cut") || !strings.HasSuffix(result.Message.Content, "image missing.png left out: no such file was saved]") {
		t.Fatalf("the note was lost: %q", result.Message.Content[len(result.Message.Content)-200:])
	}
}
