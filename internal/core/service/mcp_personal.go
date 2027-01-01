package service

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/pkg/errors"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
)

// ConnectionsPage is where a user gives their own credentials for the MCP
// servers in a personal mode.
const ConnectionsPage = "/connections"

// MCPReauthError means the principal holds no usable credential for a
// server in a personal mode. Nothing else is tried in its place: no other
// mode, no credential of somebody else.
type MCPReauthError struct {
	Server *model.MCPServer
	// Refused tells that the server refused the credential, Expired that
	// the token expired and could not be renewed.
	Refused bool
	Expired bool
}

func (e *MCPReauthError) Error() string { return "mcp: reauth_required for " + e.Server.ID }

func serverLabel(server *model.MCPServer) string {
	if server.Label != "" {
		return server.Label
	}

	return server.ID
}

// Detail says what happened and what to do, for the model and the shell. It
// never holds the credential.
func (e *MCPReauthError) Detail() string {
	name := fmt.Sprintf("the MCP server %q", serverLabel(e.Server))
	page := fmt.Sprintf("on the page \"Mes connexions\" (%s)", ConnectionsPage)

	switch {
	case e.Server.AuthMode == model.MCPAuthUserKey && e.Refused:
		return fmt.Sprintf("%s refused the personal key (reauth_required). Check it %s.", name, page)
	case e.Server.AuthMode == model.MCPAuthUserKey:
		return fmt.Sprintf("no personal key for %s (reauth_required). Enter it %s.", name, page)
	case e.Refused:
		return fmt.Sprintf("%s refused the token of the account (reauth_required). Link the account again %s.", name, page)
	case e.Expired:
		return fmt.Sprintf("the authorization for %s expired and could not be renewed (reauth_required). Link the account again %s.", name, page)
	default:
		return fmt.Sprintf("no linked account for %s (reauth_required). Link it %s.", name, page)
	}
}

func refreshNeedsCredential(server *model.MCPServer) string {
	if server.AuthMode == model.MCPAuthUserKey {
		return "« Actualiser » liste les outils avec votre propre clé : saisissez-la d'abord dans « Mes connexions »."
	}

	return "« Actualiser » liste les outils avec votre propre compte : reliez-le d'abord dans « Mes connexions »."
}

func refreshRefused(server *model.MCPServer) string {
	if server.AuthMode == model.MCPAuthUserKey {
		return "Le serveur a refusé votre clé personnelle. Vérifiez-la dans « Mes connexions »."
	}

	return "Le serveur a refusé le jeton de votre compte. Reliez-le de nouveau dans « Mes connexions »."
}

// PersonalAvailable returns port.ErrNoEncryptionKey, or the error of the
// key, when the personal modes cannot be used: what users give could not
// be sealed.
func (m *MCP) PersonalAvailable(ctx context.Context) error {
	if m.Sealer == nil {
		return errors.WithStack(port.ErrNoEncryptionKey)
	}

	return errors.WithStack(m.Sealer.Available(ctx))
}

func personalUnavailable(err error) string {
	if errors.Is(err, port.ErrNoEncryptionKey) {
		return "Les modes « Clé personnelle » et « Compte OAuth personnel » sont indisponibles : aucune clé de chiffrement n'est configurée sur l'instance (LIGHTNESS_TOKEN_ENCRYPTION_KEY_REF)."
	}

	return "Les modes « Clé personnelle » et « Compte OAuth personnel » sont indisponibles : la clé de chiffrement de l'instance est mal configurée."
}

// PersonalUnavailable is the sentence the pages show when
// PersonalAvailable fails.
func PersonalUnavailable(err error) string { return personalUnavailable(err) }

// holds tells whether a user holds a credential of the current mode of a
// server. It opens nothing.
func (m *MCP) holds(ctx context.Context, userID string, server *model.MCPServer) bool {
	stored, err := m.Store.GetMCPCredential(ctx, userID, server.ID)

	return err == nil && stored.Mode == server.AuthMode
}

func (m *MCP) open(ctx context.Context, server *model.MCPServer, sealed []byte) (string, error) {
	if m.Sealer == nil {
		return "", errors.WithStack(port.ErrNoEncryptionKey)
	}

	plain, err := m.Sealer.Open(ctx, sealed)
	if errors.Is(err, port.ErrUnsealFailed) {
		// Another key sealed it: the user gives it again.
		return "", errors.WithStack(&MCPReauthError{Server: server})
	}

	return plain, errors.WithStack(err)
}

// stored loads the credential of the principal for a server, in the
// current mode of the server.
func (m *MCP) stored(ctx context.Context, principal *Principal, server *model.MCPServer) (*model.MCPCredential, error) {
	if principal == nil || principal.User == nil {
		return nil, errors.WithStack(&MCPReauthError{Server: server})
	}

	stored, err := m.Store.GetMCPCredential(ctx, principal.User.ID, server.ID)

	switch {
	case errors.Is(err, port.ErrNotFound):
		return nil, errors.WithStack(&MCPReauthError{Server: server})
	case err != nil:
		return nil, errors.WithStack(err)
	case stored.Mode != server.AuthMode:
		return nil, errors.WithStack(&MCPReauthError{Server: server})
	}

	return stored, nil
}

// defaultLifetime is how long an access token is used when the
// authorization server does not say how long it lives.
const defaultLifetime = time.Hour

// renewMargin is how long before its expiry a token is renewed.
const renewMargin = 30 * time.Second

func (m *MCP) fresh(expiry time.Time) bool {
	return expiry.IsZero() || expiry.After(m.now().Add(renewMargin))
}

// renewLock returns the lock of the renewal of one token.
func (m *MCP) renewLock(userID, serverID string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.renewing == nil {
		m.renewing = map[string]*sync.Mutex{}
	}

	key := userID + "\x00" + serverID

	lock, ok := m.renewing[key]
	if !ok {
		lock = &sync.Mutex{}
		m.renewing[key] = lock
	}

	return lock
}

// credential returns the key or the access token of the principal for a
// server in a personal mode, renewing the token when it is about to
// expire.
func (m *MCP) credential(ctx context.Context, principal *Principal, server *model.MCPServer) (string, error) {
	stored, err := m.stored(ctx, principal, server)
	if err != nil {
		return "", err
	}

	if server.AuthMode == model.MCPAuthUserKey {
		return m.open(ctx, server, stored.Key)
	}

	if m.fresh(stored.Expiry) {
		return m.open(ctx, server, stored.AccessToken)
	}

	// One renewal at a time: a refresh token may be good for one use only,
	// and a second renewal running alongside would spend it for nothing.
	lock := m.renewLock(principal.User.ID, server.ID)
	lock.Lock()
	defer lock.Unlock()

	// Somebody may have renewed it while this one waited.
	stored, err = m.stored(ctx, principal, server)
	if err != nil {
		return "", err
	}

	if m.fresh(stored.Expiry) {
		return m.open(ctx, server, stored.AccessToken)
	}

	refresh, err := m.open(ctx, server, stored.RefreshToken)
	if err != nil {
		return "", err
	}

	if refresh == "" || m.OAuth == nil {
		return "", errors.WithStack(&MCPReauthError{Server: server, Expired: true})
	}

	token, err := m.OAuth.Refresh(ctx, m.oauthClient(server, ""), refresh)

	switch {
	case errors.Is(err, port.ErrReauthRequired):
		return "", errors.WithStack(&MCPReauthError{Server: server, Expired: true})
	case err != nil:
		return "", errors.Wrap(err, "could not renew the token")
	case token.AccessToken == "":
		return "", errors.WithStack(&MCPReauthError{Server: server, Expired: true})
	}

	// An answer that names no scope gives the same one.
	token.Scope = cmp.Or(token.Scope, stored.Scope)
	if err := m.saveTokens(ctx, principal.User.ID, server, token, stored.CreatedAt); err != nil {
		return "", err
	}

	return token.AccessToken, nil
}

// keep stores a credential given for server, unless the declaration changed
// since, or is gone: the address of today would receive a credential meant
// for the one of before. The user then gives another.
func (m *MCP) keep(ctx context.Context, server *model.MCPServer, credential *model.MCPCredential) error {
	m.saving.Lock()
	defer m.saving.Unlock()

	// Google Drive has no declaration in the catalog, and its address never
	// changes. GoogleDrive.take waits for the renewals.
	if server.ID != model.GoogleDriveServer {
		current, err := m.Store.GetMCPServer(ctx, server.ID)
		if err != nil && !errors.Is(err, port.ErrNotFound) {
			return errors.WithStack(err)
		}

		if err != nil || credentialsVoided(current, server) {
			return errors.WithStack(&MCPReauthError{Server: server})
		}
	}

	return errors.WithStack(m.Store.SaveMCPCredential(ctx, credential))
}

func (m *MCP) saveTokens(ctx context.Context, userID string, server *model.MCPServer, token *port.OAuthToken, created time.Time) error {
	if m.Sealer == nil {
		return errors.WithStack(port.ErrNoEncryptionKey)
	}

	access, err := m.Sealer.Seal(ctx, token.AccessToken)
	if err != nil {
		return errors.WithStack(err)
	}

	refresh, err := m.Sealer.Seal(ctx, token.RefreshToken)
	if err != nil {
		return errors.WithStack(err)
	}

	now := m.now()
	if created.IsZero() {
		created = now
	}

	// An answer may leave the lifetime out. With a refresh token, the
	// access token is then renewed after defaultLifetime: without a date
	// it would be used until the server refuses it, and the user asked to
	// link again an account a renewal would have kept.
	var expiry time.Time

	switch {
	case token.Lifetime > 0:
		expiry = now.Add(token.Lifetime)
	case token.RefreshToken != "":
		expiry = now.Add(defaultLifetime)
	}

	return m.keep(ctx, server, &model.MCPCredential{
		UserID: userID, ServerID: server.ID, Mode: model.MCPAuthOAuthUser,
		AccessToken: access, RefreshToken: refresh, Expiry: expiry, Scope: token.Scope, CreatedAt: created, UpdatedAt: now,
	})
}

func (m *MCP) oauthRequest(server *model.MCPServer, redirectURL string) port.OAuthRequest {
	return port.OAuthRequest{
		AuthURL: server.OAuth.AuthURL, TokenURL: server.OAuth.TokenURL, ClientID: server.OAuth.ClientID,
		ClientSecretRef: server.OAuth.ClientSecretRef, Scopes: server.OAuth.Scopes, RedirectURL: redirectURL,
		Resource: server.URL,
	}
}

// oauthClient is the OAuth client of a server, the one of Google included.
func (m *MCP) oauthClient(server *model.MCPServer, redirectURL string) port.OAuthRequest {
	request := m.oauthRequest(server, redirectURL)
	if server.ID == model.GoogleDriveServer {
		// Google knows the server by the scopes, and gives a refresh token
		// only when it is asked for one, with the consent of the user.
		request.Resource = ""
		request.Params = map[string]string{"access_type": "offline", "prompt": "consent"}
	}

	return request
}

// usable tells whether the principal may use a tool of a server, to the
// agent or in the shell, in some workspace. An administrator always may:
// "Actualiser" needs their own credential.
func (m *MCP) usable(ctx context.Context, principal *Principal, server *model.MCPServer) (bool, error) {
	if principal.IsAdmin() {
		return true, nil
	}

	tools, err := m.Store.ListMCPTools(ctx, server.ID)
	if err != nil {
		return false, errors.WithStack(err)
	}

	for _, tool := range tools {
		name := server.ID + "." + tool.Name

		if principal.Policies.Evaluate(model.ResourceServerToolAgent, name, nil).Allowed ||
			principal.Policies.Evaluate(model.ResourceServerToolShell, name, nil).Allowed {
			return true, nil
		}
	}

	return false, nil
}

// personalServer loads a server the principal may connect to, in a given
// personal mode. Anything else is port.ErrNotFound, so that the pages do
// not reveal the catalog.
func (m *MCP) personalServer(ctx context.Context, principal *Principal, id string, mode model.MCPAuthMode) (*model.MCPServer, error) {
	server, err := m.Store.GetMCPServer(ctx, id)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	if !server.Enabled || server.AuthMode != mode {
		return nil, errors.WithStack(port.ErrNotFound)
	}

	usable, err := m.usable(ctx, principal, server)
	if err != nil {
		return nil, err
	}

	if !usable {
		return nil, errors.WithStack(port.ErrNotFound)
	}

	return server, nil
}

// MCPConnectionView is a server in a personal mode, as its user sees it.
// It never holds a credential.
type MCPConnectionView struct {
	ID      string
	Label   string
	URL     string
	Mode    model.MCPAuthMode
	Enabled bool
	KeyHelp string
	KeyURL  string
	// Connected tells that the user holds a credential of the current mode.
	Connected bool
	// Transmitted says what the server receives, as on the page of the
	// administration.
	Transmitted []string
}

// Connections lists the servers in a personal mode the principal may use,
// and those for which they still hold a credential, to remove it.
func (m *MCP) Connections(ctx context.Context, principal *Principal) ([]MCPConnectionView, error) {
	servers, err := m.Store.ListMCPServers(ctx)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	held, err := m.held(ctx, principal)
	if err != nil {
		return nil, err
	}

	tools, err := m.Store.ListMCPTools(ctx, "")
	if err != nil {
		return nil, errors.WithStack(err)
	}

	views := []MCPConnectionView{}

	for _, server := range servers {
		_, holds := held[server.ID]

		if !server.AuthMode.Personal() && !holds {
			continue
		}

		usable := false
		if server.Enabled && server.AuthMode.Personal() {
			if usable, err = m.usable(ctx, principal, &server); err != nil {
				return nil, err
			}
		}

		if !usable && !holds {
			continue
		}

		views = append(views, MCPConnectionView{
			ID: server.ID, Label: serverLabel(&server), URL: server.URL, Mode: server.AuthMode, Enabled: server.Enabled && usable,
			KeyHelp: server.KeyHelp, KeyURL: server.KeyURL, Connected: held[server.ID] == server.AuthMode,
			Transmitted: transmitted(server, tools),
		})
	}

	return views, nil
}

// maxUserKey bounds a key a user types.
const maxUserKey = 4096

// SetUserKey seals and stores the key the principal typed for a server in
// the user_key mode. It replaces the previous one.
func (m *MCP) SetUserKey(ctx context.Context, principal *Principal, serverID, key string) (*model.MCPServer, error) {
	server, err := m.personalServer(ctx, principal, serverID, model.MCPAuthUserKey)
	if err != nil {
		return nil, err
	}

	// A key pasted with a line break around it is the same key.
	key = strings.TrimSpace(key)

	switch {
	case key == "":
		return nil, invalid("Saisissez la clé.")
	case len(key) > maxUserKey:
		return nil, invalid("La clé dépasse %d caractères.", maxUserKey)
	case !headerSafe(key):
		// The message does not quote the key.
		return nil, invalid("La clé contient un caractère qu'un en-tête HTTP ne peut pas porter, par exemple un retour à la ligne ou une lettre accentuée.")
	}

	if err := m.PersonalAvailable(ctx); err != nil {
		return nil, err
	}

	sealed, err := m.Sealer.Seal(ctx, key)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	// Not while the key of before is removed.
	lock := m.renewLock(principal.User.ID, server.ID)
	lock.Lock()
	defer lock.Unlock()

	now := m.now()
	created := now

	if previous, err := m.Store.GetMCPCredential(ctx, principal.User.ID, server.ID); err == nil {
		created = previous.CreatedAt
	}

	err = m.keep(ctx, server, &model.MCPCredential{
		UserID: principal.User.ID, ServerID: server.ID, Mode: model.MCPAuthUserKey, Key: sealed, CreatedAt: created, UpdatedAt: now,
	})

	if errors.As(err, new(*MCPReauthError)) {
		return nil, invalid("Le serveur vient de changer. Rechargez la page avant de saisir la clé.")
	}

	return server, err
}

// RemoveCredential removes the key or the tokens of the principal for a
// server. The next call has none. The server is returned to name it, and is
// nil when it no longer exists.
func (m *MCP) RemoveCredential(ctx context.Context, principal *Principal, serverID string) (*model.MCPServer, error) {
	if err := m.deleteCredential(ctx, principal.User.ID, serverID); err != nil {
		return nil, err
	}

	server, err := m.Store.GetMCPServer(ctx, serverID)
	if errors.Is(err, port.ErrNotFound) {
		return nil, nil
	}

	return server, errors.WithStack(err)
}

// deleteCredential waits for a renewal under way: it would write the tokens
// again.
func (m *MCP) deleteCredential(ctx context.Context, userID, serverID string) error {
	lock := m.renewLock(userID, serverID)
	lock.Lock()
	defer lock.Unlock()

	return errors.WithStack(m.Store.DeleteMCPCredential(ctx, userID, serverID))
}

// MCPTestError is a test of a connection that did not get an answer. Its
// message is meant for the page.
type MCPTestError struct {
	Message string
}

func (e *MCPTestError) Error() string { return "mcp test: " + e.Message }

// TestConnection lists the tools of a server with the credential of the
// principal, and records nothing. It returns an MCPReauthError when there
// is none or when the server refuses it.
func (m *MCP) TestConnection(ctx context.Context, principal *Principal, serverID string) (*model.MCPServer, error) {
	server, err := m.Store.GetMCPServer(ctx, serverID)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	// Only a personal mode is tested: in another mode the request would
	// carry the secret of the instance, outside any call the policies
	// govern.
	if !server.AuthMode.Personal() {
		return nil, errors.WithStack(port.ErrNotFound)
	}

	if server, err = m.personalServer(ctx, principal, serverID, server.AuthMode); err != nil {
		return nil, err
	}

	endpoint, secret, err := m.endpoint(ctx, server, principal, identityValues(principal, nil, uuid.NewString()))
	if err != nil {
		return server, err
	}

	ctx, cancel := context.WithTimeout(ctx, m.timeout())
	defer cancel()

	if _, err := m.Client.ListTools(ctx, endpoint); err != nil {
		var mcpErr *port.MCPError
		if errors.As(err, &mcpErr) && mcpErr.Kind == port.MCPUnauthorized {
			return server, errors.WithStack(&MCPReauthError{Server: server, Refused: true})
		}

		m.logger().WarnContext(ctx, "mcp connection test failed", slog.String("server", server.ID), slog.String("error", scrub(err.Error(), secret)))

		return server, errors.WithStack(&MCPTestError{Message: "Le serveur n'a pas répondu à la liste des outils."})
	}

	return server, nil
}

// mcpFlow is an authorization in progress: bound to the user, to the
// session that started it and to the server, and good for one callback.
type mcpFlow struct {
	userID   string
	session  string
	serverID string
	verifier string
	scopes   []string
	expires  time.Time
}

// Bounds of the authorizations in progress.
const (
	flowTTL  = 10 * time.Minute
	maxFlows = 10000
)

// ErrAuthorizationFlow means a callback does not match an authorization in
// progress: unknown or used state, another session, another server.
var ErrAuthorizationFlow = errors.New("the authorization flow does not match")

// BeginAuthorization starts the oauth_user flow of the principal for a
// server and returns where to send the browser. redirectURL is built by the
// caller from the configured base URL, never from the request.
func (m *MCP) BeginAuthorization(ctx context.Context, principal *Principal, serverID, redirectURL string) (string, error) {
	server, err := m.personalServer(ctx, principal, serverID, model.MCPAuthOAuthUser)
	if err != nil {
		return "", err
	}

	return m.begin(ctx, principal, server, redirectURL)
}

// begin starts the flow for a server the principal may connect to.
func (m *MCP) begin(ctx context.Context, principal *Principal, server *model.MCPServer, redirectURL string) (string, error) {
	if err := m.PersonalAvailable(ctx); err != nil {
		return "", err
	}

	if m.OAuth == nil {
		return "", errors.New("no OAuth client is configured")
	}

	// The browser of the user opens it: the rule of a server URL holds,
	// with the hosts admitted now.
	if err := m.checkURL(server.OAuth.AuthURL); err != nil {
		return "", err
	}

	state, err := randomToken()
	if err != nil {
		return "", err
	}

	verifier, err := randomToken()
	if err != nil {
		return "", err
	}

	target, err := m.OAuth.AuthURL(ctx, m.oauthClient(server, redirectURL), state, verifier)
	if err != nil {
		return "", errors.WithStack(err)
	}

	now := m.now()

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.flows == nil {
		m.flows = map[string]mcpFlow{}
	}

	for key, flow := range m.flows {
		if now.After(flow.expires) {
			delete(m.flows, key)
		}
	}

	if len(m.flows) >= maxFlows {
		return "", errors.New("too many authorizations in progress")
	}

	m.flows[state] = mcpFlow{
		userID: principal.User.ID, session: hashToken(principal.CSRFToken), serverID: server.ID, verifier: verifier, scopes: server.OAuth.Scopes, expires: now.Add(flowTTL),
	}

	return target, nil
}

// takeFlow removes the flow of a state, whatever comes next: a state is
// good for one callback.
func (m *MCP) takeFlow(state string) (mcpFlow, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	flow, ok := m.flows[state]
	delete(m.flows, state)

	return flow, ok
}

// dropFlows forgets the authorizations in progress for a server: the code
// they bring back was given by the authorization server of before.
func (m *MCP) dropFlows(serverID string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	maps.DeleteFunc(m.flows, func(_ string, flow mcpFlow) bool { return flow.serverID == serverID })
}

// CompleteAuthorization ends the flow: the state must be the one this
// session of this user started for this server, and unused. The tokens are
// sealed and stored.
func (m *MCP) CompleteAuthorization(ctx context.Context, principal *Principal, serverID, state, code, redirectURL string) (*model.MCPServer, error) {
	flow, err := m.endFlow(principal, serverID, state)
	if err != nil {
		return nil, err
	}

	server, err := m.personalServer(ctx, principal, serverID, model.MCPAuthOAuthUser)
	if err != nil {
		return nil, err
	}

	token, err := m.exchange(ctx, server, flow.verifier, code, redirectURL)
	if err != nil {
		return server, err
	}

	return server, m.link(ctx, principal, server, token)
}

// endFlow spends the state of a callback and returns its flow.
func (m *MCP) endFlow(principal *Principal, serverID, state string) (mcpFlow, error) {
	flow, ok := m.takeFlow(state)

	switch {
	case state == "" || !ok, m.now().After(flow.expires), flow.userID != principal.User.ID,
		flow.session != hashToken(principal.CSRFToken), flow.serverID != serverID:
		return mcpFlow{}, errors.WithStack(ErrAuthorizationFlow)
	}

	return flow, nil
}

func (m *MCP) exchange(ctx context.Context, server *model.MCPServer, verifier, code, redirectURL string) (*port.OAuthToken, error) {
	if code == "" {
		return nil, errors.New("the authorization server sent no code")
	}

	if m.OAuth == nil {
		return nil, errors.New("no OAuth client is configured")
	}

	token, err := m.OAuth.Exchange(ctx, m.oauthClient(server, redirectURL), code, verifier)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	if token.AccessToken == "" {
		return nil, errors.New("the authorization server sent no access token")
	}

	return token, nil
}

// link keeps the tokens the principal just got.
func (m *MCP) link(ctx context.Context, principal *Principal, server *model.MCPServer, token *port.OAuthToken) error {
	// Not while the account linked before is renewed, or removed.
	lock := m.renewLock(principal.User.ID, server.ID)
	lock.Lock()
	defer lock.Unlock()

	var created time.Time
	if previous, err := m.Store.GetMCPCredential(ctx, principal.User.ID, server.ID); err == nil {
		created = previous.CreatedAt
	}

	return m.saveTokens(ctx, principal.User.ID, server, token, created)
}
