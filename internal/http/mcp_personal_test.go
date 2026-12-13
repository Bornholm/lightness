package http_test

import (
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bornholm/lightness/internal/adapter/secret"
	"github.com/bornholm/lightness/internal/core/service"
	httpserver "github.com/bornholm/lightness/internal/http"
	"github.com/bornholm/lightness/internal/testkit"
)

// The keys the fake server accepts, by user. A key nobody was given is
// refused with 401.
const (
	aliceKey = "alice-key-7f3a9c"
	rootKey  = "root-key-51b0e2"
	carolKey = "carol-key-unknown-9d4"
)

func okFlash(t *testing.T, res *http.Response, what string) {
	t.Helper()

	if res.Request.URL.Query().Get("kind") != "ok" {
		t.Fatalf("%s answered %q", what, flashOf(res))
	}
}

func dangerFlash(t *testing.T, res *http.Response, what string, contains ...string) {
	t.Helper()

	if res.Request.URL.Query().Get("kind") != "danger" {
		t.Fatalf("%s was accepted: %q", what, flashOf(res))
	}

	for _, expected := range contains {
		if !strings.Contains(flashOf(res), expected) {
			t.Errorf("%s answered %q, without %q", what, flashOf(res), expected)
		}
	}
}

// declareUserKey declares the fake server as "perso" in the user_key mode,
// and has it accept the keys of alice and of the administrator only.
func (a *mcpApp) declareUserKey() {
	a.T.Helper()

	a.fake.RequireAuthorization(func(header http.Header) bool {
		value := header.Get("Authorization")

		return value == "Bearer "+aliceKey || value == "Bearer "+rootKey
	})

	res := a.admin.Form("/admin/mcp/servers", url.Values{
		"id": {"perso"}, "label": {"Base personnelle"}, "url": {a.fake.Endpoint}, "auth_mode": {"user_key"},
		"headers": {"X-User: {{user.email}}"}, "key_help": {"Créez une clé dans votre profil."},
		"key_url": {"https://keys.exemple.fr/profil"}, "enabled": {"true"},
	})
	okFlash(a.T, res, "declaring the server")
}

func saveKey(t *testing.T, client *testkit.Client, server, key string) *http.Response {
	t.Helper()

	return client.Form("/connections/key", url.Values{"server": {server}, "key": {key}})
}

// authorizations returns the Authorization headers the fake server received.
func authorizations(fake *testkit.MCPServer) []string {
	var out []string
	for _, request := range fake.Requests() {
		out = append(out, request.Get("Authorization"))
	}

	return out
}

// A server in the user_key mode: each user sends their own key and only
// theirs. Without a key, the tools are not offered and the command of the
// shell says where to give one. A key the server refuses is reauth_required.
// The key never shows.
func TestMCP_UserKey(t *testing.T) {
	logs := captureLogs(t)

	a := newMCPApp(t)
	a.declareUserKey()

	// "Actualiser" needs the key of the administrator who asks.
	res := a.refresh2("perso")
	dangerFlash(t, res, "a refresh without a key", "Mes connexions")

	if len(a.fake.Requests()) != 0 {
		t.Fatalf("the server was reached without a key")
	}

	if stored, _ := a.Store.GetMCPServer(t.Context(), "perso"); stored.RefreshError != "" {
		t.Errorf("the missing key of the administrator was recorded on the server: %q", stored.RefreshError)
	}

	if page := pageOf(t, a.admin, "/admin/mcp"); !strings.Contains(page, "que vous n'avez pas encore établie") ||
		!strings.Contains(page, "la clé personnelle de l&#39;utilisateur dans l&#39;en-tête Authorization") {
		t.Errorf("the page of the administration does not say what the server needs and receives")
	}

	okFlash(t, saveKey(t, a.admin, "perso", rootKey), "the key of the administrator")
	okFlash(t, a.refresh2("perso"), "the refresh with the key of the administrator")

	a.approve2("perso", "search", service.EffectRead)
	a.allow([]string{"perso.search"}, []string{"perso.search"})

	// Alice has no key: nothing is offered, the shell says where to go,
	// and the tab is told.
	if names := a.toolNames(); contains(names, "perso_search") {
		t.Fatalf("a tool is offered without a key: %v", names)
	}

	var session struct {
		Connections []struct {
			Server string `json:"server"`
			Label  string `json:"label"`
		} `json:"mcp_connections"`
		ShellCommands []string `json:"shell_commands"`
	}
	a.client.JSON(http.MethodGet, "/api/workspaces/"+a.ws+"/session?holder=tab", nil, &session)

	if len(session.Connections) != 1 || session.Connections[0].Server != "perso" || !contains(session.ShellCommands, "perso") {
		t.Fatalf("the session gives %+v", session)
	}

	before := len(a.fake.Requests())

	got := shell(t, a.client, a.ws, "perso", "", "search", "--query", "facture")
	if got.ExitCode != service.ShellExitFailed || !strings.Contains(got.Stderr, "reauth_required") ||
		!strings.Contains(got.Stderr, `"Mes connexions" (/connections)`) {
		t.Fatalf("the shell without a key answered %+v", got)
	}

	if len(a.fake.Requests()) != before {
		t.Fatalf("the server was reached without the key of the user")
	}

	page := pageOf(t, a.client, "/connections")
	for _, expected := range []string{"Base personnelle", "Aucune clé", "Créez une clé dans votre profil.", "https://keys.exemple.fr/profil", "Ce que reçoit le serveur"} {
		if !strings.Contains(page, expected) {
			t.Errorf("the page of the connections does not show %q", expected)
		}
	}

	// Alice gives her key.
	okFlash(t, saveKey(t, a.client, "perso", aliceKey), "the key of alice")

	if page := pageOf(t, a.client, "/connections"); !strings.Contains(page, "Clé enregistrée") || !strings.Contains(page, "Remplacer la clé") {
		t.Errorf("the page does not say the key is there")
	}

	if names := a.toolNames(); !contains(names, "perso_search") {
		t.Fatalf("the tool is not offered once the key is given: %v", names)
	}

	if got := shell(t, a.client, a.ws, "perso", "", "search", "--query", "facture"); got.ExitCode != 0 || !strings.Contains(got.Stdout, "Facture 2026-001") {
		t.Fatalf("the shell with the key answered %+v", got)
	}

	turn := a.askWith("perso_search", "c1", `{"query":"contrat"}`)
	if status, out := a.invoke(turn, "c1", false); status != http.StatusOK || out.Message.ToolStatus != "ok" {
		t.Fatalf("the agent with the key answered %d %+v", status, out.Message)
	}

	for _, call := range a.fake.Calls() {
		if call.Headers.Get("Authorization") != "Bearer "+aliceKey || call.Headers.Get("X-User") != "alice@exemple.fr" {
			t.Errorf("a call of alice carried %q for %q", call.Headers.Get("Authorization"), call.Headers.Get("X-User"))
		}
	}

	okFlash(t, a.client.Form("/connections/test", url.Values{"server": {"perso"}}), "the test of the key of alice")

	// Carol, of the same role, never uses the key of alice: without hers
	// she is refused, and with a key the server refuses she gets
	// reauth_required, from the shell and from the agent.
	carol := a.Login(testkit.Verified("carol@exemple.fr"))
	carolWS := createWorkspace(t, carol, a.storage.ID, "Notes de Carol")

	if status, body := carol.Raw(http.MethodPatch, "/api/workspaces/"+carolWS, map[string]string{"model_id": a.modelID}); status != http.StatusOK {
		t.Fatalf("selecting the model answered %d: %s", status, body)
	}

	calls := len(a.fake.Calls())

	if got := shell(t, carol, carolWS, "perso", "", "search", "--query", "facture"); got.ExitCode != service.ShellExitFailed || !strings.Contains(got.Stderr, "no personal key") {
		t.Fatalf("carol without a key answered %+v", got)
	}

	okFlash(t, saveKey(t, carol, "perso", carolKey), "the key of carol")

	if got := shell(t, carol, carolWS, "perso", "", "search", "--query", "facture"); got.ExitCode != service.ShellExitFailed ||
		!strings.Contains(got.Stderr, "refused the personal key (reauth_required)") {
		t.Fatalf("carol with a refused key answered %+v", got)
	}

	a.llm.Script(testkit.Reply{ToolCalls: []testkit.ReplyToolCall{{ID: "k1", Name: "perso_search", Arguments: `{"query":"x"}`}}})

	carolTurn := startTurn(t, carol, carolWS, "Cherche")
	stepTurn(t, carol, carolWS, carolTurn)

	status, raw := carol.Raw(http.MethodPost, "/api/workspaces/"+carolWS+"/turns/"+carolTurn+"/tool-calls/k1/invoke", map[string]bool{"confirmed": false})
	if status != http.StatusOK || !strings.Contains(string(raw), "reauth_required") || !strings.Contains(string(raw), `"tool_status":"error"`) {
		t.Fatalf("the agent of carol with a refused key answered %d %s", status, raw)
	}

	if test := carol.Form("/connections/test", url.Values{"server": {"perso"}}); !strings.Contains(flashOf(test), "a refusé votre clé") {
		t.Errorf("the test of a refused key answered %q", flashOf(test))
	}

	if len(a.fake.Calls()) != calls {
		t.Errorf("a call of carol reached a tool")
	}

	for _, header := range authorizations(a.fake) {
		if header != "Bearer "+aliceKey && header != "Bearer "+rootKey && header != "Bearer "+carolKey {
			t.Errorf("the server received %q", header)
		}
	}

	// Alice withdraws her key: the next call has none.
	okFlash(t, a.client.Form("/connections/remove", url.Values{"server": {"perso"}}), "the removal of the key")

	requests := len(a.fake.Requests())

	if got := shell(t, a.client, a.ws, "perso", "", "search", "--query", "facture"); got.ExitCode != service.ShellExitFailed || !strings.Contains(got.Stderr, "no personal key") {
		t.Fatalf("the shell after the removal answered %+v", got)
	}

	if len(a.fake.Requests()) != requests {
		t.Errorf("the server was reached after the removal")
	}

	// The keys show nowhere.
	entries, err := a.Store.ListAudit(t.Context(), 500)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	actions := map[string]bool{}
	for _, entry := range entries {
		actions[entry.Action+":"+entry.Status] = true
	}

	for _, expected := range []string{"mcp.credential.save:ok", "mcp.credential.test:ok", "mcp.credential.test:reauth_required", "mcp.credential.delete:ok"} {
		if !actions[expected] {
			t.Errorf("the audit misses %s", expected)
		}
	}

	credential, err := a.Store.GetMCPCredential(t.Context(), userID(t, carol), "perso")
	if err != nil {
		t.Fatalf("%+v", err)
	}

	places := map[string]string{
		"page of alice":         pageOf(t, a.client, "/connections"),
		"page of carol":         pageOf(t, carol, "/connections"),
		"administration":        pageOf(t, a.admin, "/admin/mcp"),
		"audit":                 mustJSON(t, entries),
		"logs":                  logs(),
		"session":               mustJSON(t, a.session4("tab")),
		"answer to the agent":   string(raw),
		"row of the credential": string(credential.Key),
	}

	for place, text := range places {
		for _, key := range []string{aliceKey, rootKey, carolKey} {
			if strings.Contains(text, key) {
				t.Errorf("a key is in the %s", place)
			}
		}
	}

	// Deleting the server deletes the keys of its users.
	okFlash(t, a.admin.Form("/admin/mcp/servers/delete", url.Values{"id": {"perso"}}), "the deletion of the server")

	for name, client := range map[string]*testkit.Client{"carol": carol, "the administrator": a.admin} {
		if held, err := a.Store.ListMCPCredentials(t.Context(), userID(t, client)); err != nil || len(held) != 0 {
			t.Errorf("the credentials of %s outlived the server: %v %+v", name, err, held)
		}
	}
}

// Without the encryption key of the instance, the personal modes are
// unavailable, and say so.
// The connection test is for the personal modes: on a server with a shared
// secret it would send that secret outside any call the policies govern.
func TestMCP_TestConnectionPersonalOnly(t *testing.T) {
	a := newMCPApp(t)
	a.declare()
	a.approve("search", service.EffectRead, "")
	a.allow([]string{"crm.search"}, []string{"crm.search"})

	requests := len(a.fake.Requests())

	for name, client := range map[string]*testkit.Client{"an analyst": a.client, "an administrator": a.admin} {
		if res := client.Form("/connections/test", url.Values{"server": {"crm"}}); res.StatusCode != http.StatusNotFound {
			t.Errorf("the test of a shared server by %s answered %d", name, res.StatusCode)
		}
	}

	if len(a.fake.Requests()) != requests {
		t.Errorf("the server received a request carrying the shared secret")
	}
}

func TestMCP_PersonalWithoutEncryptionKey(t *testing.T) {
	var catalog *service.MCP

	a := newMCPApp(t, func(opts *httpserver.Options) { catalog = opts.MCP })
	a.declareUserKey()
	okFlash(t, saveKey(t, a.admin, "perso", rootKey), "the key of the administrator")
	okFlash(t, a.refresh2("perso"), "the refresh")
	a.approve2("perso", "search", service.EffectRead)
	a.allow(nil, []string{"perso.search"})
	okFlash(t, saveKey(t, a.client, "perso", aliceKey), "the key of alice")

	// The operator removes the key.
	catalog.Sealer = &secret.Sealer{Secrets: secret.Resolver{}}

	res := a.admin.Form("/admin/mcp/servers", url.Values{"id": {"autre"}, "url": {a.fake.Endpoint}, "auth_mode": {"user_key"}, "enabled": {"true"}})
	dangerFlash(t, res, "a personal mode without a key", "LIGHTNESS_TOKEN_ENCRYPTION_KEY_REF")

	if page := pageOf(t, a.client, "/connections"); !strings.Contains(page, "aucune clé de chiffrement") || strings.Contains(page, `action="/connections/key"`) {
		t.Errorf("the page of the connections does not say the mode is unavailable")
	}

	if page := pageOf(t, a.admin, "/admin/mcp"); !strings.Contains(page, "aucune clé de chiffrement") {
		t.Errorf("the administration does not say the mode is unavailable")
	}

	dangerFlash(t, saveKey(t, a.client, "perso", aliceKey), "a key without the encryption key", "aucune clé de chiffrement")

	calls := len(a.fake.Calls())
	if got := shell(t, a.client, a.ws, "perso", "", "search", "--query", "x"); got.ExitCode == 0 || len(a.fake.Calls()) != calls {
		t.Errorf("a key was used without the encryption key: %+v", got)
	}
}

// The rules of the personal modes: {{user.key}} in its mode only, never in
// an imposed argument; https for the address of the key; the endpoints of
// OAuth under the rule of a server URL; Authorization set by lightness.
func TestMCP_PersonalDeclarationRules(t *testing.T) {
	a := newMCPApp(t)

	for _, form := range []url.Values{
		{"id": {"crm"}, "url": {a.fake.Endpoint}, "auth_mode": {"user_key"}, "headers": {"X-Key: {{secret}}"}},
		{"id": {"crm"}, "url": {a.fake.Endpoint}, "auth_mode": {"static"}, "secret_ref": {"env:LIGHTNESS_TEST_MCP_KEY"}, "headers": {"X-Key: {{user.key}}"}},
		{"id": {"crm"}, "url": {a.fake.Endpoint}, "auth_mode": {"none"}, "headers": {"X-Key: {{user.key}}"}},
		{"id": {"crm"}, "url": {a.fake.Endpoint}, "auth_mode": {"user_key"}, "headers": {"Authorization: Basic abc"}},
		{"id": {"crm"}, "url": {a.fake.Endpoint}, "auth_mode": {"user_key"}, "key_url": {"http://keys.exemple.fr"}},
		{"id": {"crm"}, "url": {a.fake.Endpoint}, "auth_mode": {"user_key"}, "key_url": {"javascript:alert(1)"}},
		{"id": {"crm"}, "url": {a.fake.Endpoint}, "auth_mode": {"oauth_user"}, "oauth_auth_url": {"http://auth.exemple.fr/authorize"},
			"oauth_token_url": {"https://auth.exemple.fr/token"}, "oauth_client_id": {"c"}},
		{"id": {"crm"}, "url": {a.fake.Endpoint}, "auth_mode": {"oauth_user"}, "oauth_auth_url": {"https://auth.exemple.fr/authorize"},
			"oauth_token_url": {"https://auth.exemple.fr/token"}},
		{"id": {"crm"}, "url": {a.fake.Endpoint}, "auth_mode": {"oauth_user"}, "oauth_auth_url": {"https://auth.exemple.fr/authorize"},
			"oauth_token_url": {"https://auth.exemple.fr/token"}, "oauth_client_id": {"c"}, "oauth_client_secret_ref": {"s3cr3t"}},
		{"id": {"crm"}, "url": {a.fake.Endpoint}, "auth_mode": {"oauth_user"}, "oauth_auth_url": {"https://auth.exemple.fr/authorize"},
			"oauth_token_url": {"https://auth.exemple.fr/token"}, "oauth_client_id": {"c"}, "headers": {"Authorization: Bearer x"}},
	} {
		dangerFlash(t, a.admin.Form("/admin/mcp/servers", form), "the declaration "+form.Encode())
	}

	// No header: the key goes as a bearer token.
	okFlash(t, a.admin.Form("/admin/mcp/servers", url.Values{"id": {"crm"}, "url": {a.fake.Endpoint}, "auth_mode": {"user_key"}, "enabled": {"true"}}), "a user_key server")

	stored, err := a.Store.GetMCPServer(t.Context(), "crm")
	if err != nil || len(stored.Headers) != 1 || stored.Headers[0].Value != "Bearer {{user.key}}" {
		t.Fatalf("the default header is %+v (%v)", stored, err)
	}

	okFlash(t, saveKey(t, a.admin, "crm", rootKey), "the key of the administrator")
	okFlash(t, a.refresh2("crm"), "the refresh")

	tool, err := a.Store.GetMCPTool(t.Context(), "crm", "search")
	if err != nil {
		t.Fatalf("%+v", err)
	}

	res := a.admin.Form("/admin/mcp/tools/approve", url.Values{
		"server": {"crm"}, "tool": {"search"}, "fingerprint": {tool.Fingerprint}, "effect": {"read"}, "imposed": {"workspace_id = {{user.key}}"},
	})
	dangerFlash(t, res, "an imposed {{user.key}}")

	// A key a header cannot carry is refused, and not quoted.
	res = saveKey(t, a.admin, "crm", "clé-accentuée")
	dangerFlash(t, res, "a key with an accent")

	if strings.Contains(flashOf(res), "clé-accentuée") {
		t.Errorf("the message quotes the key")
	}

	// A server nobody allowed to alice is not hers to connect to.
	if res := saveKey(t, a.client, "crm", aliceKey); res.StatusCode != http.StatusNotFound {
		t.Errorf("alice saved a key for a server she cannot use: %d %q", res.StatusCode, flashOf(res))
	}

	// Changing the address voids the keys: they were given for another
	// server.
	okFlash(t, a.admin.Form("/admin/mcp/servers", url.Values{
		"existing": {"crm"}, "url": {strings.Replace(a.fake.Endpoint, "/mcp", "/autre", 1)}, "auth_mode": {"user_key"}, "enabled": {"true"},
	}), "the change of address")

	if held, _ := a.Store.ListMCPCredentials(t.Context(), userID(t, a.admin)); len(held) != 0 {
		t.Errorf("a key outlived the change of address: %+v", held)
	}
}

// M-09 and the oauth_user mode: PKCE, resource, a state bound to the session
// and good once, a return address from the configuration, renewal under a
// lock, and reauth_required without a fallback when the renewal cannot be
// done.
func TestM09_OAuthUser(t *testing.T) {
	logs := captureLogs(t)

	var catalog *service.MCP

	a := newMCPApp(t, func(opts *httpserver.Options) { catalog = opts.MCP })

	clock := &testClock{now: time.Now()}
	catalog.Now = clock.Now

	auth := testkit.NewAuthServer(t, "lightness-mcp", a.fake.Endpoint)
	a.fake.RequireAuthorization(auth.Bearer)

	res := a.admin.Form("/admin/mcp/servers", url.Values{
		"id": {"forge"}, "label": {"Forge"}, "url": {a.fake.Endpoint}, "auth_mode": {"oauth_user"},
		"oauth_auth_url": {auth.AuthURL()}, "oauth_token_url": {auth.TokenURL()}, "oauth_client_id": {"lightness-mcp"},
		"oauth_scopes": {"mcp read"}, "enabled": {"true"},
	})
	okFlash(t, res, "declaring the server")

	dangerFlash(t, a.refresh2("forge"), "a refresh without a linked account", "Mes connexions")

	// The administrator links their account. The return address comes from
	// the configuration, whatever Host the request claims.
	auth.Grant("root")

	location := startLink(t, a.admin, "forge", "evil.exemple.org")

	target, err := url.Parse(location)
	if err != nil || !strings.HasPrefix(location, auth.AuthURL()) {
		t.Fatalf("the link went to %q", location)
	}

	query := target.Query()
	if got := query.Get("redirect_uri"); got != a.Server.URL+"/mcp/forge/callback" {
		t.Errorf("the return address is %q", got)
	}

	if query.Get("resource") != a.fake.Endpoint || query.Get("code_challenge_method") != "S256" || query.Get("scope") != "mcp read" {
		t.Errorf("the authorization request is %v", query)
	}

	callback := authorizeAt(t, location)
	okFlash(t, a.admin.Do(http.MethodGet, callback, "", nil), "the callback of the administrator")

	if auth.Exchanges() != 1 {
		t.Fatalf("the token endpoint exchanged %d codes", auth.Exchanges())
	}

	// The same callback again: the state is spent.
	dangerFlash(t, a.admin.Do(http.MethodGet, callback, "", nil), "a replayed state", "déjà servi")

	okFlash(t, a.refresh2("forge"), "the refresh with the account of the administrator")
	a.approve2("forge", "search", service.EffectRead)
	a.allow([]string{"forge.search"}, []string{"forge.search"})

	// A state started in one session is refused in another one, even of
	// the same user, and in the session of somebody else.
	auth.Grant("alice")

	location = startLink(t, a.client, "forge", "")
	callback = authorizeAt(t, location)

	otherSession := a.Login(testkit.Verified("alice@exemple.fr"))
	dangerFlash(t, otherSession.Do(http.MethodGet, callback, "", nil), "a state of another session")

	if auth.Exchanges() != 1 {
		t.Fatalf("a code was exchanged for another session")
	}

	location = startLink(t, a.client, "forge", "")
	callback = authorizeAt(t, location)

	bob := a.Login(testkit.Verified("bob@exemple.fr"))
	if res := bob.Do(http.MethodGet, callback, "", nil); res.Request.URL.Query().Get("kind") == "ok" {
		t.Fatalf("bob completed the flow of alice")
	}

	// Alice links her account for real.
	location = startLink(t, a.client, "forge", "")
	okFlash(t, a.client.Do(http.MethodGet, authorizeAt(t, location), "", nil), "the callback of alice")

	if page := pageOf(t, a.client, "/connections"); !strings.Contains(page, "Compte relié") || !strings.Contains(page, "le jeton d&#39;accès OAuth de l&#39;utilisateur dans l&#39;en-tête Authorization") {
		t.Errorf("the page does not show the linked account and what the server receives")
	}

	if got := shell(t, a.client, a.ws, "forge", "", "search", "--query", "facture"); got.ExitCode != 0 {
		t.Fatalf("the shell with a linked account answered %+v", got)
	}

	first := lastAuthorization(a.fake)
	if holder, ok := auth.Holder(strings.TrimPrefix(first, "Bearer ")); !ok || holder != "alice" {
		t.Fatalf("the server received a token of %q", holder)
	}

	// The token is about to expire: two calls at once renew it once.
	clock.Advance(2 * time.Hour)

	var wg sync.WaitGroup

	outs := make([]shellOut, 2)
	for i := range outs {
		wg.Add(1)

		go func() {
			defer wg.Done()

			outs[i] = shell(t, a.client, a.ws, "forge", "", "search", "--query", "contrat")
		}()
	}

	wg.Wait()

	for _, out := range outs {
		if out.ExitCode != 0 {
			t.Fatalf("a call during the renewal answered %+v", out)
		}
	}

	if auth.Refreshes() != 1 {
		t.Fatalf("the token was renewed %d times", auth.Refreshes())
	}

	if renewed := lastAuthorization(a.fake); renewed == first {
		t.Errorf("the expired token was sent again")
	}

	// The renewal is refused: reauth_required, and nothing reaches the
	// server.
	clock.Advance(2 * time.Hour)
	auth.FailRefresh(true)

	requests := len(a.fake.Requests())

	got := shell(t, a.client, a.ws, "forge", "", "search", "--query", "contrat")
	if got.ExitCode != service.ShellExitFailed || !strings.Contains(got.Stderr, "expired and could not be renewed (reauth_required)") {
		t.Fatalf("a refused renewal answered %+v", got)
	}

	turn := a.askWith("forge_search", "o1", `{"query":"contrat"}`)
	if status, out := a.invoke(turn, "o1", false); status != http.StatusOK || out.Message.ToolStatus != "error" || !strings.Contains(out.Message.Content, "reauth_required") {
		t.Fatalf("the agent after a refused renewal answered %d %+v", status, out.Message)
	}

	if len(a.fake.Requests()) != requests {
		t.Fatalf("the server was reached after a refused renewal")
	}

	// M-09: an expired token without a refresh token. Linked again, with a
	// server that issues no refresh token.
	auth.FailRefresh(false)
	auth.NoRefresh(true)

	location = startLink(t, a.client, "forge", "")
	okFlash(t, a.client.Do(http.MethodGet, authorizeAt(t, location), "", nil), "the second link of alice")

	if got := shell(t, a.client, a.ws, "forge", "", "search", "--query", "contrat"); got.ExitCode != 0 {
		t.Fatalf("the shell with the new token answered %+v", got)
	}

	clock.Advance(2 * time.Hour)

	refreshes, requests := auth.Refreshes(), len(a.fake.Requests())

	if got := shell(t, a.client, a.ws, "forge", "", "search", "--query", "contrat"); got.ExitCode != service.ShellExitFailed || !strings.Contains(got.Stderr, "reauth_required") {
		t.Fatalf("an expired token without refresh answered %+v", got)
	}

	if auth.Refreshes() != refreshes || len(a.fake.Requests()) != requests {
		t.Fatalf("an expired token without refresh was renewed or sent")
	}

	if test := a.client.Form("/connections/test", url.Values{"server": {"forge"}}); !strings.Contains(flashOf(test), "a expiré") {
		t.Errorf("the test of an expired token answered %q", flashOf(test))
	}

	// Unlinked: the next call has no token.
	okFlash(t, a.client.Form("/connections/remove", url.Values{"server": {"forge"}}), "the unlinking")

	if names := a.toolNames(); contains(names, "forge_search") {
		t.Errorf("a tool is offered after the unlinking: %v", names)
	}

	// Neither the session cookie nor a token of the sign-in reached the
	// server, and no token shows anywhere.
	for _, request := range a.fake.Requests() {
		if request.Get("Cookie") != "" || strings.Contains(request.Get("Authorization"), "eyJ") {
			t.Errorf("the server received %q / %q", request.Get("Cookie"), request.Get("Authorization"))
		}
	}

	entries, err := a.Store.ListAudit(t.Context(), 500)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	actions := map[string]bool{}
	for _, entry := range entries {
		actions[entry.Action+":"+entry.Status] = true
	}

	for _, expected := range []string{"mcp.credential.link:ok", "mcp.credential.link:refused", "mcp.credential.unlink:ok"} {
		if !actions[expected] {
			t.Errorf("the audit misses %s", expected)
		}
	}

	places := map[string]string{
		"page":           pageOf(t, a.client, "/connections"),
		"administration": pageOf(t, a.admin, "/admin/mcp"),
		"audit":          mustJSON(t, entries),
		"logs":           logs(),
	}

	for place, text := range places {
		if strings.Contains(text, "at-") && strings.Contains(text, "-alice") || strings.Contains(text, "rt-") && strings.Contains(text, "-root") {
			t.Errorf("a token is in the %s", place)
		}
	}
}

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = c.now.Add(d)
}

// startLink posts the form that links an account and returns where the
// server sends the browser, without following it. host, when set, replaces
// the Host header of the request.
func startLink(t *testing.T, client *testkit.Client, server, host string) string {
	t.Helper()

	req, err := http.NewRequest(http.MethodGet, client.Base+"/mcp/"+server+"/link", nil)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	noFollow := *client.HTTP
	noFollow.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	if host != "" {
		// The jar would pick the cookies of the forged host: the session
		// goes by hand.
		for _, cookie := range client.HTTP.Jar.Cookies(req.URL) {
			req.AddCookie(cookie)
		}

		req.Host, noFollow.Jar = host, nil
	}

	res, err := noFollow.Do(req)
	if err != nil {
		t.Fatalf("%+v", err)
	}
	res.Body.Close()

	if res.StatusCode != http.StatusSeeOther {
		t.Fatalf("starting the link answered %d", res.StatusCode)
	}

	return res.Header.Get("Location")
}

// authorizeAt goes to the authorization endpoint and returns the path of
// the callback it sends back to, with its code and state.
func authorizeAt(t *testing.T, location string) string {
	t.Helper()

	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	res, err := client.Get(location)
	if err != nil {
		t.Fatalf("%+v", err)
	}
	res.Body.Close()

	if res.StatusCode != http.StatusFound {
		t.Fatalf("the authorization endpoint answered %d", res.StatusCode)
	}

	callback, err := url.Parse(res.Header.Get("Location"))
	if err != nil {
		t.Fatalf("%+v", err)
	}

	return callback.RequestURI()
}

func lastAuthorization(fake *testkit.MCPServer) string {
	calls := fake.Calls()
	if len(calls) == 0 {
		return ""
	}

	return calls[len(calls)-1].Headers.Get("Authorization")
}

func (a *mcpApp) refresh2(id string) *http.Response {
	a.T.Helper()

	return a.admin.Form("/admin/mcp/servers/refresh", url.Values{"id": {id}})
}

func (a *mcpApp) approve2(server, tool, effect string) {
	a.T.Helper()

	stored, err := a.Store.GetMCPTool(a.T.Context(), server, tool)
	if err != nil {
		a.T.Fatalf("%+v", err)
	}

	res := a.admin.Form("/admin/mcp/tools/approve", url.Values{
		"server": {server}, "tool": {tool}, "fingerprint": {stored.Fingerprint}, "effect": {effect},
	})
	okFlash(a.T, res, "approving "+server+"."+tool)
}

func userID(t *testing.T, client *testkit.Client) string {
	t.Helper()

	var me struct {
		ID string `json:"id"`
	}

	if status := client.JSON(http.MethodGet, "/api/me", nil, &me); status != http.StatusOK || me.ID == "" {
		t.Fatalf("/api/me answered %d", status)
	}

	return me.ID
}

func startTurn(t *testing.T, client *testkit.Client, ws, content string) string {
	t.Helper()

	var out struct {
		Turn turnOut `json:"turn"`
	}

	if status := client.JSON(http.MethodPost, "/api/workspaces/"+ws+"/turns", map[string]string{"content": content, "holder": "tab"}, &out); status != http.StatusCreated {
		t.Fatalf("starting a turn answered %d", status)
	}

	return out.Turn.ID
}

func stepTurn(t *testing.T, client *testkit.Client, ws, turn string) {
	t.Helper()

	if status, raw := client.Raw(http.MethodPost, "/api/workspaces/"+ws+"/turns/"+turn+"/steps", nil); status != http.StatusOK {
		t.Fatalf("the step answered %d: %.300s", status, raw)
	}
}
