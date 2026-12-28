package http_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
	httpserver "github.com/bornholm/lightness/internal/http"
	"github.com/bornholm/lightness/internal/testkit"
)

// allowShares publishes the policy of the role with a right to share.
func (a *modelApp) allowShares(shares model.ListRule, days int) {
	a.PublishPolicy("analyst", model.PolicyDocument{
		Storages: model.ListRule{Allow: []string{a.storage.ID}}, Models: model.ListRule{Allow: []string{a.modelID, a.safe}},
		Tools: model.ListRule{Allow: allTools}, ServerToolsAgent: model.ListRule{Allow: []string{"library.search"}},
		Objects: map[string]*model.ListRule{"library/collection": {Allow: []string{model.Wildcard}}},
		Shares:  shares, Limits: model.Limits{ShareDays: days},
	})
}

func (a *modelApp) share(body map[string]any) (int, string, testkit.APIError) {
	a.T.Helper()

	var out struct {
		URL string `json:"url"`
	}
	status, raw := a.client.Raw(http.MethodPost, "/api/workspaces/"+a.ws+"/shares", body)
	if status == http.StatusCreated {
		if err := json.Unmarshal(raw, &out); err != nil {
			a.T.Fatal(err)
		}
	}

	var apiErr testkit.APIError
	_ = json.Unmarshal(raw, &apiErr)

	return status, out.URL, apiErr
}

// public opens an address as somebody without an account.
func (a *modelApp) public(address string) (int, http.Header, string) {
	a.T.Helper()

	parsed, err := url.Parse(address)
	if err != nil {
		a.T.Fatal(err)
	}
	res, err := http.Get(a.client.Base + parsed.RequestURI())
	if err != nil {
		a.T.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		a.T.Fatal(err)
	}

	return res.StatusCode, res.Header, string(body)
}

// say adds messages to the conversation, after what it holds.
func (a *modelApp) say(messages ...model.Message) {
	a.T.Helper()

	turn := &model.Turn{WorkspaceID: a.ws, Status: model.TurnRunning, ModelID: a.modelID, StartedAt: time.Now()}
	if err := a.Store.CreateTurn(a.T.Context(), turn, &messages[0]); err != nil {
		a.T.Fatal(err)
	}
	for i := range messages[1:] {
		messages[i+1].WorkspaceID, messages[i+1].TurnID = a.ws, turn.ID
		if err := a.Store.AppendMessage(a.T.Context(), &messages[i+1]); err != nil {
			a.T.Fatal(err)
		}
	}
	if err := a.Store.MoveTurn(a.T.Context(), turn.ID, []model.TurnStatus{model.TurnRunning}, model.TurnDone, "", time.Now()); err != nil {
		a.T.Fatal(err)
	}
}

func user(content string) model.Message { return model.Message{Role: model.RoleUser, Content: content} }

func TestShare_NeedsARight(t *testing.T) {
	a := newModelApp(t)
	a.publish(map[string]string{"notes.txt": "bonjour"})

	file := map[string]any{"kind": "file", "path": "notes.txt", "days": 1}
	if status, _, _ := a.share(file); status != http.StatusForbidden {
		t.Fatalf("a policy without the family shares nothing, got %d", status)
	}

	a.allowShares(model.ListRule{Allow: []string{"file"}}, 0)
	if status, _, _ := a.share(map[string]any{"kind": "conversation", "title": "x", "days": 1}); status != http.StatusForbidden {
		t.Fatalf("the right to files is not the one to conversations, got %d", status)
	}
	status, link, _ := a.share(file)
	if status != http.StatusCreated {
		t.Fatalf("share answered %d", status)
	}
	if status, _, _ := a.public(link); status != http.StatusOK {
		t.Fatalf("the link answered %d", status)
	}

	// The instance closes what exists too.
	a.PublishPolicy("", model.PolicyDocument{Shares: model.ListRule{Deny: []string{"file"}}})
	if status, _, _ := a.public(link); status != http.StatusNotFound {
		t.Fatalf("a link the policies forbid answered %d", status)
	}
	if status, _, _ := a.public(link + "/file"); status != http.StatusNotFound {
		t.Fatalf("the file of a link the policies forbid answered %d", status)
	}
}

func TestShare_FileIsACopy(t *testing.T) {
	a := newModelApp(t)
	a.allowShares(model.ListRule{Allow: []string{model.Wildcard}}, 10)
	a.publish(map[string]string{"secret/notes.txt": "version <b>un</b>", "page.html": "<script>parent.x=1</script>"})

	_, link, _ := a.share(map[string]any{"kind": "file", "path": "secret/notes.txt", "days": 10})
	_, other, _ := a.share(map[string]any{"kind": "file", "path": "secret/notes.txt", "days": 10})
	token := link[strings.LastIndex(link, "/")+1:]
	if len(token) != 43 || link == other {
		t.Fatalf("each link has its own 256 bits: %q, %q", link, other)
	}

	a.publish(map[string]string{"secret/notes.txt": "version deux"})
	status, header, body := a.public(link)
	if status != http.StatusOK || !strings.Contains(body, "version &lt;b&gt;un&lt;/b&gt;") || strings.Contains(body, "deux") {
		t.Fatalf("the page shows the copy, as text: %d %s", status, body)
	}
	for _, leaked := range []string{"secret/", a.ws, "alice", "Alice"} {
		if strings.Contains(body, leaked) {
			t.Fatalf("the public page names %q", leaked)
		}
	}
	if header.Get("X-Robots-Tag") == "" || header.Get("Cache-Control") != "no-store" || header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("headers of the page: %v", header)
	}

	_, header, body = a.public(link + "/file")
	if body != "version <b>un</b>" || !strings.HasPrefix(header.Get("Content-Disposition"), "attachment") {
		t.Fatalf("a text is downloaded: %v", header)
	}

	_, page, _ := a.share(map[string]any{"kind": "file", "path": "page.html", "days": 1})
	_, header, _ = a.public(page + "/file")
	if header.Get("Content-Security-Policy") != httpserver.PreviewCSP || !strings.HasPrefix(header.Get("Content-Type"), "text/html") {
		t.Fatalf("a shared page runs without origin nor network: %v", header)
	}

	for name, body := range map[string]map[string]any{
		"too long":  {"kind": "file", "path": "page.html", "days": 11},
		"no day":    {"kind": "file", "path": "page.html"},
		"no file":   {"kind": "file", "path": "absent.txt", "days": 1},
		"no title":  {"kind": "conversation", "days": 1},
		"empty":     {"kind": "conversation", "title": "x", "days": 1},
		"no a path": {"kind": "file", "path": "../notes.txt", "days": 1},
	} {
		if status, _, _ := a.share(body); status != http.StatusUnprocessableEntity {
			t.Errorf("%s answered %d", name, status)
		}
	}
}

func TestShare_Conversation(t *testing.T) {
	a := newModelApp(t)
	a.allowShares(model.ListRule{Allow: []string{model.Wildcard}}, 0)
	a.say(user("avant la remise à zéro"))
	if status, _ := a.client.Raw(http.MethodPost, "/api/workspaces/"+a.ws+"/reset", map[string]any{}); status >= 300 {
		t.Fatalf("reset answered %d", status)
	}
	a.say(user("ma question"),
		model.Message{Role: model.RoleAssistant, ToolCalls: []model.ToolCallRecord{{ID: "c1", Name: "read_file", Arguments: `{"path":"prive.txt"}`}}},
		model.Message{Role: model.RoleTool, ToolCallID: "c1", ToolName: "read_file", ToolStatus: model.ToolOK, Content: "contenu lu"},
		model.Message{Role: model.RoleAssistant, Content: "ma réponse </script>"})
	a.say(model.Message{Role: model.RoleUser, Command: "/chercher toiture", Content: "extrait ajouté"})

	talk := map[string]any{"kind": "conversation", "title": "Bilan", "days": 7}
	status, link, apiErr := a.share(talk)
	if status != http.StatusCreated {
		t.Fatalf("share answered %d %v", status, apiErr)
	}
	a.say(user("la suite"))

	_, _, body := a.public(link)
	for _, want := range []string{"Bilan", "ma question", "ma réponse", "/chercher toiture"} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	for _, out := range []string{"avant la remise", "prive.txt", "contenu lu", "extrait ajouté", "la suite", "réponse </script>"} {
		if strings.Contains(body, out) {
			t.Errorf("the page holds %q", out)
		}
	}

	// The conversation reads an open collection, restricted once shared.
	use := []model.ObjectUse{{WorkspaceID: a.ws, ObjectID: a.open.ID, Name: a.open.Name, UsedAt: time.Now()}}
	if err := a.Store.RecordObjectUses(t.Context(), use); err != nil {
		t.Fatal(err)
	}
	_, link, _ = a.share(talk)
	if status, _, _ := a.public(link); status != http.StatusOK {
		t.Fatalf("an open collection does not prevent sharing, got %d", status)
	}
	a.open.Models = []string{a.safe}
	a.save(a.open)
	if status, _, _ := a.public(link); status != http.StatusNotFound {
		t.Fatalf("the collection is restricted since, the link answered %d", status)
	}
	if status, _, apiErr := a.share(talk); status != http.StatusUnprocessableEntity || apiErr.Error.Code != "share_restricted" {
		t.Fatalf("a conversation that read a restricted collection answered %d %v", status, apiErr)
	}
}

func TestShare_EndsWithItsOwner(t *testing.T) {
	a := newModelApp(t)
	a.allowShares(model.ListRule{Allow: []string{model.Wildcard}}, 0)
	a.publish(map[string]string{"notes.txt": "bonjour"})
	file := map[string]any{"kind": "file", "path": "notes.txt", "days": 1}

	id := func() string {
		shares, err := a.Store.ListShares(t.Context(), "", time.Now())
		if err != nil || len(shares) != 1 {
			t.Fatalf("shares: %v %v", shares, err)
		}

		return shares[0].ID
	}
	gone := func(link, why string) {
		t.Helper()
		if status, _, _ := a.public(link); status != http.StatusNotFound {
			t.Fatalf("%s: the link answered %d", why, status)
		}
	}

	_, link, _ := a.share(file)
	bob := a.Login(testkit.Verified("bob@exemple.fr"))
	bob.Form("/shares/delete", url.Values{"id": {id()}})
	if status, _, _ := a.public(link); status != http.StatusOK {
		t.Fatalf("somebody else revoked the link")
	}
	a.client.Form("/shares/delete", url.Values{"id": {id()}})
	gone(link, "revoked by its owner")

	_, link, _ = a.share(file)
	admin := a.Login(testkit.Verified(testkit.AdminEmail))
	if _, raw := admin.Raw(http.MethodGet, "/admin/shares", nil); strings.Contains(string(raw), link) || !strings.Contains(string(raw), "notes.txt") {
		t.Fatal("the administration lists the share without its address")
	}
	admin.Form("/admin/shares/delete", url.Values{"id": {id()}})
	gone(link, "revoked by an administrator")

	_, link, _ = a.share(file)
	token := link[strings.LastIndex(link, "/")+1:]
	if _, err := a.Store.ShareByToken(t.Context(), token, time.Now().Add(25*time.Hour)); err == nil {
		t.Fatal("the share outlives its day")
	}
	entries, err := a.Store.ListAudit(t.Context(), 100)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, entry := range entries {
		if strings.HasPrefix(entry.Action, "share.") {
			seen++
		}
		if strings.Contains(entry.Target, token) || strings.Contains(entry.Target, "notes.txt") {
			t.Fatalf("the journal holds the address or the name: %+v", entry)
		}
	}
	if seen != 5 {
		t.Fatalf("the journal has %d entries of shares", seen)
	}

	ws, err := a.Store.GetWorkspace(t.Context(), a.ws)
	if err != nil {
		t.Fatal(err)
	}
	if status, raw := a.client.Raw(http.MethodDelete, "/api/workspaces/"+a.ws, map[string]any{"confirm_name": ws.Name}); status >= 300 {
		t.Fatalf("delete answered %d %s", status, raw)
	}
	gone(link, "its workspace is deleted")
}
