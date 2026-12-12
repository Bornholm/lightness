package http_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/bornholm/lightness/internal/core/chat"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/testkit"
)

func analystRules() []model.AffiliationRule {
	return []model.AffiliationRule{
		{Kind: model.SelectorEmail, Value: "l.bernard@exemple.fr", Enabled: false},
		{Kind: model.SelectorDomain, Value: "exemple.fr", Enabled: true, Role: "analyst"},
	}
}

// AC-01, through the real sign-in flow.
func TestAC01_Affiliation(t *testing.T) {
	app := testkit.NewApp(t)
	app.PublishRules(analystRules()...)

	refused := map[string]testkit.Account{
		"rule_disabled":    testkit.Verified("l.bernard@exemple.fr"),
		"email_unverified": {Subject: "u1", Email: "c.morel@exemple.fr", EmailVerified: false},
		"no_match":         testkit.Verified("x@autre.example"),
	}

	for reason, account := range refused {
		client, res := app.TryLogin(account)
		if res.Request.URL.Path != "/login" || res.Request.URL.Query().Get("denied") != reason {
			t.Errorf("%s: expected a refusal for %q, landed on %s", account.Email, reason, res.Request.URL)
		}

		if status := client.JSON(http.MethodGet, "/api/me", nil, nil); status != http.StatusUnauthorized {
			t.Errorf("%s: a refused sign-in must not open a session, /api/me answered %d", account.Email, status)
		}
	}

	// Each refusal leaves a trace, with its reason and without the email.
	entries, err := app.Store.ListAudit(t.Context(), 50)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	traced := map[string]bool{}

	for _, entry := range entries {
		if entry.Action == "auth.sign_in" && entry.Decision == "denied" {
			traced[entry.Status] = true
		}

		if strings.Contains(entry.Actor+entry.Target+entry.Status, "@") {
			t.Errorf("the audit holds an address: %+v", entry)
		}
	}

	for reason := range refused {
		if !traced[reason] {
			t.Errorf("the refusal %q left no audit entry", reason)
		}
	}

	client := app.Login(testkit.Verified("c.morel@exemple.fr"))

	var me struct {
		Role  string `json:"role"`
		Admin bool   `json:"admin"`
	}
	client.JSON(http.MethodGet, "/api/me", nil, &me)

	if me.Role != "analyst" || me.Admin {
		t.Errorf("unexpected principal: %+v", me)
	}

	// The administration does not exist for an analyst.
	if status, _ := client.Raw(http.MethodGet, "/admin/affiliations", nil); status != http.StatusNotFound {
		t.Errorf("expected 404 on the administration, got %d", status)
	}
}

// IAM-03: publishing a rule cuts an open session on its next request.
func TestRevocationAppliesToOpenSession(t *testing.T) {
	app := testkit.NewApp(t)
	app.PublishRules(analystRules()...)

	client := app.Login(testkit.Verified("c.morel@exemple.fr"))

	app.PublishRules(model.AffiliationRule{Kind: model.SelectorEmail, Value: "c.morel@exemple.fr", Enabled: false})

	var body testkit.APIError
	if status := client.JSON(http.MethodGet, "/api/models", nil, &body); status != http.StatusForbidden || body.Error.Code != "access_denied" {
		t.Errorf("expected access_denied, got %d %+v", status, body)
	}
}

func TestCSRF_WriteWithoutTokenIsRefused(t *testing.T) {
	app := testkit.NewApp(t)
	client := app.Login(testkit.Verified(testkit.AdminEmail))

	client.CSRF = ""

	if status, _ := client.Raw(http.MethodPost, "/api/llm/completions", map[string]any{}); status != http.StatusForbidden {
		t.Errorf("expected 403 without a CSRF token, got %d", status)
	}
}

type catalog struct {
	app *testkit.App
	llm *testkit.LLM
	ids map[string]string
}

// newCatalog creates one API-key provider with three models and lets the
// analyst role use the first two.
func newCatalog(t *testing.T) *catalog {
	t.Helper()

	app := testkit.NewApp(t)
	app.PublishRules(analystRules()...)

	fake := testkit.NewLLM(t)
	t.Setenv("LIGHTNESS_TEST_LLM_KEY", "instance-key")

	ctx := context.Background()

	provider := &model.LLMProvider{
		Name: "Fake", Kind: "openai", BaseURL: fake.BaseURL(),
		AuthMode: model.AuthAPIKey, SecretRef: "env:LIGHTNESS_TEST_LLM_KEY", Enabled: true,
	}
	if err := app.Store.SaveProvider(ctx, provider); err != nil {
		t.Fatalf("%+v", err)
	}

	c := &catalog{app: app, llm: fake, ids: map[string]string{"provider": provider.ID}}

	for _, name := range []string{"m1", "m2", "m3"} {
		m := &model.LLMModel{ProviderID: provider.ID, Name: name, Label: name, ContextWindow: 8000, MaxOutputTokens: 1000, Enabled: true}
		if err := app.Store.SaveModel(ctx, m); err != nil {
			t.Fatalf("%+v", err)
		}
		c.ids[name] = m.ID
	}

	app.PublishPolicy("analyst", model.PolicyDocument{Models: model.ListRule{Allow: []string{c.ids["m1"], c.ids["m2"]}}})

	return c
}

func complete(client *testkit.Client, modelID string) (int, []byte) {
	return client.Raw(http.MethodPost, "/api/llm/completions", map[string]any{
		"model":    modelID,
		"messages": []chat.Message{{Role: chat.RoleUser, Content: "bonjour"}},
	})
}

// AC-02.
func TestAC02_ModelChoice(t *testing.T) {
	c := newCatalog(t)
	client := c.app.Login(testkit.Verified("c.morel@exemple.fr"))

	var listed struct {
		Models []model.CatalogEntry `json:"models"`
	}
	client.JSON(http.MethodGet, "/api/models", nil, &listed)

	if len(listed.Models) != 2 {
		t.Fatalf("expected two models, got %+v", listed.Models)
	}
	for _, entry := range listed.Models {
		if entry.ModelID == c.ids["m3"] {
			t.Errorf("the forbidden model is listed")
		}
	}

	// A direct call naming the third model is refused before any upstream
	// request.
	status, raw := complete(client, c.ids["m3"])

	var body testkit.APIError
	_ = json.Unmarshal(raw, &body)

	if status != http.StatusForbidden || body.Error.Code != "model_not_allowed" || body.Error.Reason != "role_not_allowed" {
		t.Errorf("expected model_not_allowed, got %d %s", status, raw)
	}
	if body.Error.Rule != "role:analyst@1" {
		t.Errorf("the refusal should name its rule, got %q", body.Error.Rule)
	}
	if calls := c.llm.Calls(); len(calls) != 0 {
		t.Errorf("the provider must not be called for a refused model, got %d calls", len(calls))
	}

	status, raw = complete(client, c.ids["m1"])
	if status != http.StatusOK {
		t.Fatalf("expected a stream, got %d %s", status, raw)
	}

	events := testkit.ParseSSE(raw)
	if len(events) < 2 || events[len(events)-1].Name != "done" {
		t.Fatalf("unexpected events: %s", raw)
	}

	var done struct {
		Message chat.Message `json:"message"`
		ModelID string       `json:"model_id"`
	}
	_ = json.Unmarshal(events[len(events)-1].Data, &done)

	if done.Message.Content != "ok" || done.ModelID != c.ids["m1"] {
		t.Errorf("unexpected completion: %+v", done)
	}

	calls := c.llm.Calls()
	if len(calls) != 1 || calls[0].Authorization != "Bearer instance-key" || calls[0].Model != "m1" {
		t.Errorf("unexpected upstream call: %+v", calls)
	}
}

// LLM-04: a model removed mid-session is refused on the next send, and an
// instance interdiction beats the role.
func TestModelWithdrawnIsRefusedOnNextSend(t *testing.T) {
	c := newCatalog(t)
	client := c.app.Login(testkit.Verified("c.morel@exemple.fr"))

	if status, raw := complete(client, c.ids["m1"]); status != http.StatusOK {
		t.Fatalf("expected a stream, got %d %s", status, raw)
	}

	c.app.PublishPolicy("", model.PolicyDocument{Models: model.ListRule{Deny: []string{c.ids["m1"]}}})

	status, raw := complete(client, c.ids["m1"])

	var body testkit.APIError
	_ = json.Unmarshal(raw, &body)

	if status != http.StatusForbidden || body.Error.Reason != "instance_deny" {
		t.Errorf("expected instance_deny, got %d %s", status, raw)
	}
	if len(c.llm.Calls()) != 1 {
		t.Errorf("no fallback model may be called")
	}
}

// AC-03.
func TestAC03_UserTokenProvider(t *testing.T) {
	app := testkit.NewApp(t)
	app.PublishRules(analystRules()...)

	fake := testkit.NewLLM(t)
	ctx := context.Background()

	t.Setenv("LIGHTNESS_TEST_LLM_KEY", "instance-key")

	provider := &model.LLMProvider{
		Name: "Forge IA", Kind: "openai", BaseURL: fake.BaseURL(), AuthMode: model.AuthUserToken, Enabled: true,
		// A leftover key reference: it must never be used as a fallback.
		SecretRef: "env:LIGHTNESS_TEST_LLM_KEY",
		OAuth: model.OAuthClient{
			Issuer: app.IdP.Issuer(), ClientID: "llm-client", Audience: "https://llm.exemple.fr", Scopes: []string{"llm"},
		},
	}
	if err := app.Store.SaveProvider(ctx, provider); err != nil {
		t.Fatalf("%+v", err)
	}

	m := &model.LLMModel{ProviderID: provider.ID, Name: "qwen", Label: "qwen", ContextWindow: 8000, MaxOutputTokens: 1000, Enabled: true}
	if err := app.Store.SaveModel(ctx, m); err != nil {
		t.Fatalf("%+v", err)
	}

	app.PublishPolicy("analyst", model.PolicyDocument{Models: model.ListRule{Allow: []string{m.ID}}})

	account := testkit.Verified("c.morel@exemple.fr")
	client := app.Login(account)

	// Not linked yet: no call, and no fallback to the instance key.
	status, raw := complete(client, m.ID)

	var body testkit.APIError
	_ = json.Unmarshal(raw, &body)

	if status != http.StatusConflict || body.Error.Code != "reauth_required" || body.Error.ProviderID != provider.ID {
		t.Fatalf("expected reauth_required, got %d %s", status, raw)
	}
	if len(fake.Calls()) != 0 {
		t.Fatalf("the provider was called without a user token")
	}

	// Link the account: a separate authorization, for the provider audience.
	app.IdP.TokenTTL = time.Second

	res := client.Do(http.MethodGet, "/llm/"+url.PathEscape(provider.ID)+"/link", "", nil)
	res.Body.Close()

	if res.StatusCode != http.StatusOK {
		t.Fatalf("the link flow failed: %d on %s", res.StatusCode, res.Request.URL)
	}

	if got := app.IdP.Audiences[len(app.IdP.Audiences)-1]; got != "https://llm.exemple.fr" {
		t.Errorf("the authorization did not ask for the provider audience, got %q", got)
	}

	if status, raw := complete(client, m.ID); status != http.StatusOK {
		t.Fatalf("expected a stream once linked, got %d %s", status, raw)
	}

	calls := fake.Calls()
	if len(calls) != 1 {
		t.Fatalf("expected one upstream call, got %d", len(calls))
	}

	auth := calls[0].Authorization
	if !strings.HasPrefix(auth, "Bearer access-") || !strings.HasSuffix(auth, "|aud=https://llm.exemple.fr") {
		t.Errorf("the provider did not receive the token issued for it: %q", auth)
	}
	if strings.Contains(auth, "instance-key") || strings.HasPrefix(auth, "Bearer eyJ") {
		t.Errorf("the provider received an instance key or an identity token: %q", auth)
	}

	// The token expires. It is refreshed without asking the user.
	time.Sleep(1100 * time.Millisecond)

	if status, raw := complete(client, m.ID); status != http.StatusOK {
		t.Fatalf("expected a refreshed token to work, got %d %s", status, raw)
	}
	if calls := fake.Calls(); calls[1].Authorization == auth {
		t.Errorf("the expired token was sent again")
	}

	// The refresh is refused: the user must link again, nothing is sent.
	time.Sleep(1100 * time.Millisecond)
	app.IdP.FailRefresh = true

	status, raw = complete(client, m.ID)
	_ = json.Unmarshal(raw, &body)

	if status != http.StatusConflict || body.Error.Code != "reauth_required" {
		t.Errorf("expected reauth_required after a failed refresh, got %d %s", status, raw)
	}
	if len(fake.Calls()) != 2 {
		t.Errorf("a call was made after the refresh failed")
	}
}

// LLM-03: a redirect to another origin must not carry the credential.
func TestCredentialDoesNotFollowRedirect(t *testing.T) {
	c := newCatalog(t)
	client := c.app.Login(testkit.Verified("c.morel@exemple.fr"))

	other := testkit.NewLLM(t)
	c.llm.Script(testkit.Reply{RedirectTo: other.BaseURL() + "/chat/completions"})

	status, raw := complete(client, c.ids["m1"])
	if status != http.StatusOK {
		t.Fatalf("expected an event stream carrying the error, got %d %s", status, raw)
	}

	events := testkit.ParseSSE(raw)
	if len(events) == 0 || events[len(events)-1].Name != "error" {
		t.Errorf("expected an error event, got %s", raw)
	}
	if len(other.Calls()) != 0 {
		t.Errorf("the credential followed a redirect to another origin")
	}
}

// The administration forms, end to end: a rule set drafted, simulated and
// published by an administrator changes who gets in.
func TestAdminPublishesAffiliations(t *testing.T) {
	app := testkit.NewApp(t)
	admin := app.Login(testkit.Verified(testkit.AdminEmail))

	if res := admin.Form("/admin/roles", url.Values{"name": {"analyst"}}); res.StatusCode != http.StatusOK {
		t.Fatalf("role creation failed: %d", res.StatusCode)
	}

	form := url.Values{
		"kind":    {"domain"},
		"value":   {"Exemple.fr"},
		"enabled": {"true"},
		"role":    {"analyst"},
		"action":  {"save"},
	}
	if res := admin.Form("/admin/affiliations", form); res.StatusCode != http.StatusOK {
		t.Fatalf("draft save failed: %d", res.StatusCode)
	}

	// A draft changes nothing.
	if _, res := app.TryLogin(testkit.Verified("c.morel@exemple.fr")); res.Request.URL.Path != "/login" {
		t.Fatalf("a draft must not apply")
	}

	form.Set("action", "publish")
	if res := admin.Form("/admin/affiliations", form); res.StatusCode != http.StatusOK {
		t.Fatalf("publication failed: %d", res.StatusCode)
	}

	app.Login(testkit.Verified("c.morel@exemple.fr"))

	// An enabled rule pointing at an unknown role is refused.
	form.Set("role", "ghost")
	if res := admin.Form("/admin/affiliations", form); res.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("expected 422 for an unknown role, got %d", res.StatusCode)
	}
}
