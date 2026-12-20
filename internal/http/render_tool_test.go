package http_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/bornholm/lightness/internal/core/model"
	httpserver "github.com/bornholm/lightness/internal/http"
	"github.com/bornholm/lightness/internal/testkit"
)

// render.pdf prints a page the shell hands over, such as the output of
// amatl, to PDF. The browser loads it by an address of the preview that
// serves this page alone, for this rendering alone.
func TestRenderPDFTool(t *testing.T) {
	a, fake := newRenderApp(t)

	policy := func(shell, agent []string) {
		a.PublishPolicy("analyst", model.PolicyDocument{
			Storages: model.ListRule{Allow: []string{a.storage.ID}}, Models: model.ListRule{Allow: []string{a.modelID}},
			Tools: model.ListRule{Allow: allTools}, ShellCommands: model.ListRule{Allow: []string{model.Wildcard}},
			ServerToolsShell: model.ListRule{Allow: shell}, ServerToolsAgent: model.ListRule{Allow: agent},
		})
	}

	page := "<!DOCTYPE html><html><body><h1>Rapport</h1></body></html>"

	// Without the right to the tool in the shell, the command is refused.
	policy(nil, nil)

	if out := shell(t, a.client, a.ws, "render", page, "pdf", "--html", "-"); out.ExitCode != 126 {
		t.Fatalf("render pdf without the right ran: %+v", out)
	}

	policy([]string{"render.pdf"}, []string{"render.pdf"})

	out := shell(t, a.client, a.ws, "render", page+"\n", "pdf", "--html", "-", "--paper", "A4", "--wait-for", "[data-rendered]")
	if out.ExitCode != 0 || out.Stdout != "%PDF "+page {
		t.Fatalf("unexpected output: %+v", out)
	}

	form := fake.last()
	if form["route"] != "/forms/chromium/convert/url" || form["waitForSelector"] != "[data-rendered]" || form["paperWidth"] != "210mm" ||
		!strings.HasPrefix(form["url"], a.Server.URL+"/preview/") || !strings.HasSuffix(form["url"], "/index.html") {
		t.Errorf("unexpected form sent to the renderer: %+v", form)
	}

	if form["csp"] != httpserver.PreviewCSP {
		t.Errorf("the page was served under %q", form["csp"])
	}

	// The address served this rendering alone.
	if res, err := http.Get(form["url"]); err != nil || res.StatusCode != http.StatusNotFound {
		t.Errorf("the page is still served after its rendering: %v %v", res.StatusCode, err)
	}

	// The token serves no other file, of the workspace or not.
	other := strings.TrimSuffix(form["url"], "index.html") + "secret.html"
	if res, err := http.Get(other); err != nil || res.StatusCode != http.StatusNotFound {
		t.Errorf("%s answered %v", other, res.StatusCode)
	}

	// Refused before the renderer is called: an unknown paper, an empty page.
	count := fake.count()

	if out := shell(t, a.client, a.ws, "render", page, "pdf", "--html", "-", "--paper", "A0"); out.ExitCode == 0 || !strings.Contains(out.Stderr, "paper") {
		t.Errorf("an unknown paper was accepted: %+v", out)
	}

	if out := shell(t, a.client, a.ws, "render", "", "pdf", "--html", "-"); out.ExitCode == 0 || !strings.Contains(out.Stderr, "empty") {
		t.Errorf("an empty page was accepted: %+v", out)
	}

	// A page of "-" is a call meant for the shell: the agent has no standard input.
	if out := shell(t, a.client, a.ws, "render", "-\n", "pdf", "--html", "-"); out.ExitCode == 0 || !strings.Contains(out.Stderr, "standard input only in the shell") {
		t.Errorf("a page of - was accepted: %+v", out)
	}

	if fake.count() != count {
		t.Errorf("a refused page reached the renderer")
	}

	// The administration names it, for the policies.
	admin := a.Login(testkit.Verified(testkit.AdminEmail))
	if _, page := admin.Raw(http.MethodGet, "/admin/tools", nil); !strings.Contains(string(page), "render.pdf") {
		t.Errorf("the administration does not list render.pdf")
	}

	// The agent is offered the tool too, as render_pdf.
	var session struct {
		Tools []struct {
			Spec struct{ Name string } `json:"spec"`
		} `json:"tools"`
	}

	if status := a.client.JSON(http.MethodGet, "/api/workspaces/"+a.ws+"/session?holder=tab", nil, &session); status != http.StatusOK {
		t.Fatalf("the session answered %d", status)
	}

	found := false
	for _, tool := range session.Tools {
		found = found || tool.Spec.Name == "render_pdf"
	}

	if !found {
		t.Errorf("the agent is not offered render_pdf: %+v", session.Tools)
	}
}

// Without a rendering service, render.pdf is not offered at all.
func TestRenderPDFToolUnavailable(t *testing.T) {
	a := newAgentApp(t, 8000)

	a.PublishPolicy("analyst", model.PolicyDocument{
		Storages: model.ListRule{Allow: []string{a.storage.ID}}, Models: model.ListRule{Allow: []string{a.modelID}},
		Tools: model.ListRule{Allow: allTools}, ShellCommands: model.ListRule{Allow: []string{model.Wildcard}},
		ServerToolsShell: model.ListRule{Allow: []string{model.Wildcard}},
	})

	if out := shell(t, a.client, a.ws, "render", "<p>x</p>", "pdf", "--html", "-"); out.ExitCode != 126 {
		t.Errorf("render pdf ran without a rendering service: %+v", out)
	}
}
