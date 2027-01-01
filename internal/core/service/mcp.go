package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"mime"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/pkg/errors"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/schema"
)

// Sources of server tools.
const (
	SourcePlugin = "plugin"
	SourceMCP    = "mcp"
)

// DefaultMCPTimeout is the time budget of one call to an MCP server, the
// default budget of a plugin tool.
const DefaultMCPTimeout = 30 * time.Second

var (
	mcpServerID = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	mcpToolName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	headerName  = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+.^_`|~-]{1,64}$")
)

// reservedHeaders are the headers the transport sets itself, and those that
// would let a header of the administrator speak for the protocol.
var reservedHeaders = []string{
	"accept", "connection", "content-length", "content-type", "cookie", "expect", "host", "keep-alive",
	"last-event-id", "mcp-protocol-version", "mcp-session-id", "proxy-authorization", "proxy-connection",
	"te", "trailer", "transfer-encoding", "upgrade",
}

// MCPConfigError is a declaration the administrator has to correct. Its
// message is meant for the page.
type MCPConfigError struct {
	Message string
}

func (e *MCPConfigError) Error() string { return "mcp configuration: " + e.Message }

func invalid(format string, args ...any) error {
	return errors.WithStack(&MCPConfigError{Message: fmt.Sprintf(format, args...)})
}

// MCP is the catalog of the remote MCP servers and the way their tools are
// called. The browser never speaks to a server: lightness holds the client,
// the secrets and the trace.
type MCP struct {
	Store   port.MCPStore
	Client  port.MCPClient
	Secrets port.SecretResolver
	// Sealer seals what users give in the personal modes. Nil, or without
	// a key, these modes are unavailable.
	Sealer port.SecretSealer
	// OAuth runs the flow of the oauth_user mode. Its requests to the
	// token endpoint go through the network guard of the MCP servers.
	OAuth port.UserOAuth
	// AllowedHosts are the hosts the operator admits inside its network.
	// Only they may be reached over plain HTTP.
	AllowedHosts []string
	// Taken tells whether a name is already a command of the shell or the
	// source of other server tools. A server cannot take it.
	Taken func(name string) bool
	// Timeout bounds one call. Zero is DefaultMCPTimeout.
	Timeout time.Duration
	Now     func() time.Time
	Logger  *slog.Logger

	mu sync.Mutex
	// flows are the authorizations in progress, by state.
	flows map[string]mcpFlow
	// renewing serialises the refresh of the token of one user for one
	// server.
	renewing map[string]*sync.Mutex
	// saving is held while a declaration or a credential is written, never
	// during a request: what is written is checked against the declaration
	// of that moment. See keep and unchanged. One lock serves every server,
	// for a few writes to the database, and only within this process.
	saving sync.Mutex
}

func (m *MCP) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}

	return time.Now()
}

func (m *MCP) timeout() time.Duration {
	if m.Timeout > 0 {
		return m.Timeout
	}

	return DefaultMCPTimeout
}

func (m *MCP) logger() *slog.Logger {
	if m.Logger != nil {
		return m.Logger
	}

	return slog.Default()
}

// MCP tool states, as the administration shows them.
const (
	MCPToolApproved = "approved"
	MCPToolNew      = "new"
	MCPToolChanged  = "changed"
	MCPToolRemoved  = "removed"
	MCPToolInvalid  = "invalid"
)

// MCPToolView is a tool with what the administration shows of it.
type MCPToolView struct {
	model.MCPTool
	State string
	// Suggested is the effect the annotations of the server suggest.
	Suggested string
}

// MCPServerView is a server and its tools for the administration.
type MCPServerView struct {
	model.MCPServer
	Tools []MCPToolView
	// Transmitted says which data about the user and the workspace the
	// server receives, and where.
	Transmitted []string
	// Connected tells, in a personal mode, whether the administrator who
	// looks holds a credential: "Actualiser" lists the tools with it.
	Connected bool
}

// SuggestedEffect is what the annotations of a tool suggest. It prefills
// the choice of the administrator and decides nothing.
func SuggestedEffect(annotations model.MCPAnnotations) string {
	if annotations.ReadOnly {
		return EffectRead
	}

	return EffectModify
}

func toolState(tool model.MCPTool) string {
	switch {
	case tool.Invalid != "":
		return MCPToolInvalid
	case !tool.Listed:
		return MCPToolRemoved
	case tool.Approved == nil:
		return MCPToolNew
	case tool.ApprovedFingerprint != tool.Fingerprint:
		return MCPToolChanged
	default:
		return MCPToolApproved
	}
}

// Servers lists the servers and their tools for the administration, as the
// principal sees them.
func (m *MCP) Servers(ctx context.Context, principal *Principal) ([]MCPServerView, error) {
	servers, err := m.Store.ListMCPServers(ctx)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	tools, err := m.Store.ListMCPTools(ctx, "")
	if err != nil {
		return nil, errors.WithStack(err)
	}

	views := make([]MCPServerView, 0, len(servers))

	for _, server := range servers {
		view := MCPServerView{MCPServer: server, Transmitted: transmitted(server, tools)}

		if server.AuthMode.Personal() && principal != nil && principal.User != nil {
			view.Connected = m.holds(ctx, principal.User.ID, &server)
		}

		for _, tool := range tools {
			if tool.ServerID == server.ID {
				view.Tools = append(view.Tools, MCPToolView{MCPTool: tool, State: toolState(tool), Suggested: SuggestedEffect(tool.Annotations)})
			}
		}

		views = append(views, view)
	}

	return views, nil
}

// transmitted describes the identity data a server receives.
func transmitted(server model.MCPServer, tools []model.MCPTool) []string {
	var out []string

	if server.AuthMode == model.MCPAuthOAuthUser {
		out = append(out, "le jeton d'accès OAuth de l'utilisateur dans l'en-tête Authorization")
	}

	for _, header := range server.Headers {
		names, _ := TemplateVariablesOf(header.Value)
		for _, name := range names {
			switch name {
			case VarSecret:
			case VarUserKey:
				out = append(out, fmt.Sprintf("la clé personnelle de l'utilisateur dans l'en-tête %s", header.Name))
			default:
				out = append(out, fmt.Sprintf("{{%s}} dans l'en-tête %s", name, header.Name))
			}
		}
	}

	for _, tool := range tools {
		if tool.ServerID != server.ID {
			continue
		}

		arguments := make([]string, 0, len(tool.Imposed))
		for argument := range tool.Imposed {
			arguments = append(arguments, argument)
		}

		slices.Sort(arguments)

		for _, argument := range arguments {
			names, _ := TemplateVariablesOf(tool.Imposed[argument])
			for _, name := range names {
				out = append(out, fmt.Sprintf("{{%s}} dans l'argument %s de %s", name, argument, tool.Name))
			}
		}
	}

	return out
}

// CheckServer validates a declaration and completes it: the default header
// of the static and user_key modes, and what another mode does not use
// dropped.
func (m *MCP) CheckServer(server *model.MCPServer) error {
	server.ID = strings.TrimSpace(server.ID)
	server.Label = strings.TrimSpace(server.Label)
	server.URL = strings.TrimSpace(server.URL)
	server.SecretRef = strings.TrimSpace(server.SecretRef)
	server.KeyHelp = strings.TrimSpace(server.KeyHelp)
	server.KeyURL = strings.TrimSpace(server.KeyURL)

	if !mcpServerID.MatchString(server.ID) {
		return invalid("L'identifiant doit commencer par une lettre minuscule et ne contenir que des minuscules, des chiffres et des tirets, 32 caractères au plus.")
	}

	if err := m.checkURL(server.URL); err != nil {
		return err
	}

	if !server.AuthMode.Personal() {
		server.KeyHelp, server.KeyURL = "", ""
	}

	if server.AuthMode != model.MCPAuthOAuthUser {
		server.OAuth = model.OAuthClient{}
	}

	switch server.AuthMode {
	case model.MCPAuthNone:
		server.SecretRef = ""
	case model.MCPAuthStatic:
		if !validSecretRef(server.SecretRef) {
			return invalid("En-têtes fixes : saisissez le secret, ou donnez sa référence sous la forme env:NOM ou file:/chemin.")
		}
	case model.MCPAuthUserKey:
		server.SecretRef = ""

		if err := m.checkUserKey(server); err != nil {
			return err
		}
	case model.MCPAuthOAuthUser:
		server.SecretRef, server.KeyHelp, server.KeyURL = "", "", ""

		if err := m.checkOAuth(&server.OAuth); err != nil {
			return err
		}
	default:
		return invalid("Mode d'authentification non pris en charge.")
	}

	usesSecret, usesKey := false, false
	seen := map[string]bool{}

	for i, header := range server.Headers {
		header.Name = strings.TrimSpace(header.Name)
		header.Value = strings.TrimSpace(header.Value)
		server.Headers[i] = header

		lower := strings.ToLower(header.Name)

		switch {
		case !headerName.MatchString(header.Name):
			return invalid("Nom d'en-tête invalide : « %s ».", header.Name)
		case slices.Contains(reservedHeaders, lower) || strings.HasPrefix(lower, "proxy-") || strings.HasPrefix(lower, "sec-"):
			return invalid("L'en-tête « %s » est posé par lightness lui-même.", header.Name)
		case seen[lower]:
			return invalid("L'en-tête « %s » est déclaré deux fois.", header.Name)
		}

		seen[lower] = true

		names, err := TemplateVariablesOf(header.Value)
		if err != nil {
			return invalid("La valeur de l'en-tête « %s » est refusée : variable inconnue ou accolades incomplètes.", header.Name)
		}

		// A refresh and a connection test have no workspace: a header that
		// named one would list the tools under another identity than the
		// calls. An imposed argument carries the workspace instead.
		if slices.Contains(names, VarWorkspaceID) || slices.Contains(names, VarWorkspaceName) {
			return invalid("L'en-tête « %s » ne peut pas utiliser une variable de workspace. Liez-la à un argument imposé de l'outil.", header.Name)
		}

		if !headerSafe(renderTemplate(header.Value, TemplateValues{})) {
			return invalid("La valeur de l'en-tête « %s » contient un caractère qu'un en-tête ne peut pas porter.", header.Name)
		}

		usesSecret = usesSecret || slices.Contains(names, VarSecret)
		usesKey = usesKey || slices.Contains(names, VarUserKey)
	}

	switch {
	case server.AuthMode != model.MCPAuthStatic && usesSecret:
		return invalid("Seul le mode « En-têtes fixes » peut utiliser {{secret}}.")
	case server.AuthMode != model.MCPAuthUserKey && usesKey:
		return invalid("Seul le mode « Clé personnelle » peut utiliser {{user.key}}.")
	case server.AuthMode == model.MCPAuthOAuthUser && seen["authorization"]:
		return invalid("En mode « Compte OAuth personnel », lightness pose lui-même l'en-tête Authorization.")
	case server.AuthMode == model.MCPAuthStatic && !usesSecret:
		if seen["authorization"] {
			return invalid("En-têtes fixes : un en-tête doit utiliser {{secret}}.")
		}

		server.Headers = append(server.Headers, model.MCPHeader{Name: "Authorization", Value: "Bearer {{secret}}"})
	case server.AuthMode == model.MCPAuthUserKey && !usesKey:
		if seen["authorization"] {
			return invalid("Clé personnelle : un en-tête doit utiliser {{user.key}}.")
		}

		server.Headers = append(server.Headers, model.MCPHeader{Name: "Authorization", Value: "Bearer {{user.key}}"})
	}

	return nil
}

// maxKeyHelp bounds the help text of the user_key mode.
const maxKeyHelp = 300

func (m *MCP) checkUserKey(server *model.MCPServer) error {
	if len([]rune(server.KeyHelp)) > maxKeyHelp {
		return invalid("Le texte d'aide est limité à %d caractères.", maxKeyHelp)
	}

	if server.KeyURL == "" {
		return nil
	}

	parsed, err := url.Parse(server.KeyURL)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil {
		return invalid("L'adresse où obtenir la clé doit commencer par https://.")
	}

	return nil
}

// checkOAuth validates the client of the oauth_user mode. The browser of
// the user opens the authorization endpoint, and lightness calls the token
// endpoint: both follow the rule of the URL of a server.
func (m *MCP) checkOAuth(client *model.OAuthClient) error {
	client.Issuer, client.Audience = "", ""
	client.AuthURL = strings.TrimSpace(client.AuthURL)
	client.TokenURL = strings.TrimSpace(client.TokenURL)
	client.ClientID = strings.TrimSpace(client.ClientID)
	client.ClientSecretRef = strings.TrimSpace(client.ClientSecretRef)

	scopes := []string{}
	for _, scope := range client.Scopes {
		scopes = append(scopes, strings.Fields(scope)...)
	}

	client.Scopes = scopes

	switch {
	case client.AuthURL == "" || client.TokenURL == "":
		return invalid("Compte OAuth personnel : indiquez l'endpoint d'autorisation et l'endpoint de jeton.")
	case client.ClientID == "":
		return invalid("Compte OAuth personnel : indiquez l'identifiant du client.")
	case client.ClientSecretRef != "" && !validSecretRef(client.ClientSecretRef):
		return invalid("Compte OAuth personnel : saisissez le secret du client, ou donnez sa référence sous la forme env:NOM ou file:/chemin. Laissez-le vide pour un client public.")
	}

	for _, endpoint := range []string{client.AuthURL, client.TokenURL} {
		if err := m.checkURL(endpoint); err != nil {
			return err
		}
	}

	return nil
}

// validSecretRef accepts a sealed secret too: the handler of the form refuses
// one given as a reference.
func validSecretRef(ref string) bool {
	scheme, rest, ok := strings.Cut(ref, ":")

	return ok && rest != "" && (scheme == "env" || scheme == "file" || scheme+":" == port.SealedRefPrefix)
}

func (m *MCP) allowedHost(host string) bool {
	for _, allowed := range m.AllowedHosts {
		if strings.EqualFold(strings.TrimSuffix(strings.TrimSpace(allowed), "."), strings.TrimSuffix(host, ".")) {
			return true
		}
	}

	return false
}

func (m *MCP) checkURL(raw string) error {
	parsed, err := url.Parse(raw)

	switch {
	case err != nil || parsed.Host == "" || parsed.Opaque != "":
		return invalid("L'URL doit être absolue, par exemple https://amx.exemple.fr/mcp.")
	case parsed.User != nil:
		return invalid("L'URL ne peut pas porter d'identifiants. Utilisez le mode « En-têtes fixes ».")
	case parsed.Fragment != "":
		return invalid("L'URL ne peut pas porter de fragment.")
	case parsed.Scheme == "https":
		return nil
	case parsed.Scheme == "http" && m.allowedHost(parsed.Hostname()):
		return nil
	case parsed.Scheme == "http":
		return invalid("HTTP sans chiffrement n'est admis que pour un hôte listé dans LIGHTNESS_MCP_ALLOWED_HOSTS.")
	default:
		return invalid("L'URL doit commencer par https://.")
	}
}

// SaveServer creates or replaces a declaration. A server whose address or
// authentication changes keeps its tools: their approval holds for what
// they say, and a refresh compares them again.
func (m *MCP) SaveServer(ctx context.Context, server *model.MCPServer, creating bool) error {
	if err := m.CheckServer(server); err != nil {
		return err
	}

	// Only a new server is refused a taken identifier. One declared before
	// a plugin took its name must stay editable, to be renamed or removed.
	if creating && m.Taken != nil && m.Taken(server.ID) {
		return invalid("L'identifiant « %s » est déjà pris par une commande du shell ou par un plugin.", server.ID)
	}

	if server.AuthMode.Personal() {
		if err := m.PersonalAvailable(ctx); err != nil {
			return invalid("%s", personalUnavailable(err))
		}
	}

	now := m.now()
	server.UpdatedAt = now

	if creating {
		server.CreatedAt = now
		err := m.Store.CreateMCPServer(ctx, server)

		if errors.Is(err, port.ErrConflict) {
			return invalid("Un serveur MCP porte déjà l'identifiant « %s ».", server.ID)
		}

		return errors.WithStack(err)
	}

	m.saving.Lock()
	defer m.saving.Unlock()

	existing, err := m.Store.GetMCPServer(ctx, server.ID)
	if err != nil {
		return errors.WithStack(err)
	}

	server.CreatedAt, server.RefreshedAt, server.RefreshError = existing.CreatedAt, existing.RefreshedAt, existing.RefreshError

	// A key or a token was given for one server and one mode: another
	// address, mode or authorization server would receive what was not
	// meant for it. They go first: if the declaration is then not saved,
	// users enter them again, and nothing was sent where it should not.
	// keep refuses those a request under way brings back later.
	if credentialsVoided(existing, server) {
		m.dropFlows(server.ID)

		if err := m.Store.DeleteMCPCredential(ctx, "", server.ID); err != nil {
			return errors.WithStack(err)
		}
	}

	return errors.WithStack(m.Store.SaveMCPServer(ctx, server))
}

func credentialsVoided(before, after *model.MCPServer) bool {
	return before.AuthMode != after.AuthMode || before.URL != after.URL ||
		before.OAuth.AuthURL != after.OAuth.AuthURL || before.OAuth.TokenURL != after.OAuth.TokenURL || before.OAuth.ClientID != after.OAuth.ClientID
}

// SetEnabled turns a server on or off. The tools of a server that is off
// are neither offered nor callable.
func (m *MCP) SetEnabled(ctx context.Context, id string, enabled bool) error {
	m.saving.Lock()
	defer m.saving.Unlock()

	server, err := m.Store.GetMCPServer(ctx, id)
	if err != nil {
		return errors.WithStack(err)
	}

	server.Enabled = enabled
	server.UpdatedAt = m.now()

	return errors.WithStack(m.Store.SaveMCPServer(ctx, server))
}

// DeleteServer removes a server and the snapshots of its tools.
func (m *MCP) DeleteServer(ctx context.Context, id string) error {
	m.saving.Lock()
	defer m.saving.Unlock()

	m.dropFlows(id)

	return errors.WithStack(m.Store.DeleteMCPServer(ctx, id))
}

// Fingerprint is the SHA-256 of what a tool says of itself: its name, its
// description and its input schema.
func Fingerprint(name string, definition model.MCPToolDefinition) string {
	raw, _ := json.Marshal([]string{name, definition.Description, definition.Input})
	sum := sha256.Sum256(raw)

	return hex.EncodeToString(sum[:])
}

// canonicalSchema writes a schema with sorted keys, so that the same schema
// always has the same fingerprint.
func canonicalSchema(raw json.RawMessage) (string, error) {
	if len(raw) == 0 {
		return `{"type":"object"}`, nil
	}

	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", errors.WithStack(err)
	}

	if _, ok := value.(map[string]any); !ok {
		return "", errors.New("the input schema is not an object")
	}

	out, err := json.Marshal(value)

	return string(out), errors.WithStack(err)
}

// RefreshError is a listing of tools that failed. Its message is meant for
// the page and holds no secret.
type RefreshError struct {
	Message string
}

func (e *RefreshError) Error() string { return "mcp refresh: " + e.Message }

// Refresh lists the tools of a server and records a snapshot of each. A tool
// that is new, or whose fingerprint changed, is suspended until the
// administrator approves it: a server cannot change what a tool says after
// the fact to steer the agent.
func (m *MCP) Refresh(ctx context.Context, principal *Principal, id string) error {
	server, err := m.Store.GetMCPServer(ctx, id)
	if err != nil {
		return errors.WithStack(err)
	}

	values := identityValues(principal, nil, uuid.NewString())

	endpoint, secret, err := m.endpoint(ctx, server, principal, values)

	var reauth *MCPReauthError

	switch {
	case errors.As(err, &reauth):
		// The identity is the one of the administrator who asks: the
		// failure says nothing of the server, and is not recorded on it.
		return errors.WithStack(&RefreshError{Message: refreshNeedsCredential(server)})
	case errors.Is(err, port.ErrUnsealFailed):
		return m.refreshFailed(ctx, server, "Le secret enregistré ne peut plus être lu, la clé de chiffrement a changé. Saisissez-le de nouveau.", err, "")
	case err != nil:
		return m.refreshFailed(ctx, server, "Le secret du serveur n'a pas pu être lu.", err, "")
	}

	// The budget bounds the answer of the server, not the writes that
	// record it: a late answer must still be saved.
	listCtx, cancel := context.WithTimeout(ctx, m.timeout())
	descriptions, err := m.Client.ListTools(listCtx, endpoint)

	cancel()

	if err != nil {
		var mcpErr *port.MCPError
		if server.AuthMode.Personal() && errors.As(err, &mcpErr) && mcpErr.Kind == port.MCPUnauthorized {
			return errors.WithStack(&RefreshError{Message: refreshRefused(server)})
		}

		return m.refreshFailed(ctx, server, "Le serveur n'a pas répondu à la liste des outils.", err, secret)
	}

	m.saving.Lock()
	defer m.saving.Unlock()

	if server, err = m.unchanged(ctx, server); err != nil {
		return err
	}

	existing, err := m.Store.ListMCPTools(ctx, server.ID)
	if err != nil {
		return errors.WithStack(err)
	}

	known := map[string]model.MCPTool{}
	for _, tool := range existing {
		known[tool.Name] = tool
	}

	now := m.now()
	listed := map[string]bool{}

	for _, description := range descriptions {
		if listed[description.Name] {
			continue
		}

		listed[description.Name] = true

		tool, ok := known[description.Name]
		if !ok {
			tool = model.MCPTool{ServerID: server.ID, Name: description.Name, FirstSeen: now}
		}

		tool.Listed, tool.Invalid, tool.Annotations, tool.UpdatedAt = true, "", description.Annotations, now
		tool.Definition = model.MCPToolDefinition{Description: description.Description}

		input, err := canonicalSchema(description.Input)

		switch {
		case !mcpToolName.MatchString(description.Name):
			tool.Invalid = "Nom d'outil refusé : lettres, chiffres, « _ » et « - » seulement, 64 caractères au plus."
		case len(server.ID)+1+len(description.Name) > 64:
			tool.Invalid = "Nom d'outil trop long une fois préfixé par l'identifiant du serveur."
		case err != nil:
			tool.Invalid = "Schéma d'entrée illisible."
		case schema.Check([]byte(input)) != nil:
			tool.Invalid = "Schéma d'entrée refusé : ce n'est pas un schéma JSON utilisable sans référence externe."
		}

		tool.Definition.Input = input
		tool.Fingerprint = Fingerprint(tool.Name, tool.Definition)

		if err := m.Store.SaveMCPTool(ctx, &tool); err != nil {
			return errors.WithStack(err)
		}
	}

	for _, tool := range existing {
		if !listed[tool.Name] && tool.Listed {
			tool.Listed, tool.UpdatedAt = false, now
			if err := m.Store.SaveMCPTool(ctx, &tool); err != nil {
				return errors.WithStack(err)
			}
		}
	}

	server.RefreshedAt, server.RefreshError = &now, ""

	return errors.WithStack(m.Store.SaveMCPServer(ctx, server))
}

// unchanged loads the server again once it has answered, with m.saving held.
// It fails when the administrator changed or removed it meanwhile: the answer
// says nothing of the server of today, and nothing of it is recorded.
func (m *MCP) unchanged(ctx context.Context, asked *model.MCPServer) (*model.MCPServer, error) {
	current, err := m.Store.GetMCPServer(ctx, asked.ID)
	if err != nil && !errors.Is(err, port.ErrNotFound) {
		return nil, errors.WithStack(err)
	}

	if err != nil || credentialsVoided(current, asked) {
		return nil, errors.WithStack(&RefreshError{Message: "Le serveur a changé pendant la lecture de ses outils. Actualisez-le de nouveau."})
	}

	return current, nil
}

func (m *MCP) refreshFailed(ctx context.Context, server *model.MCPServer, message string, cause error, secret string) error {
	detail := scrub(cause.Error(), secret)

	m.logger().WarnContext(ctx, "mcp refresh failed", slog.String("server", server.ID), slog.String("error", detail))

	ctx = context.WithoutCancel(ctx)

	m.saving.Lock()
	defer m.saving.Unlock()

	server, err := m.unchanged(ctx, server)
	if err != nil {
		return err
	}

	server.RefreshError = message + " " + detail
	if err := m.Store.SaveMCPServer(ctx, server); err != nil {
		return errors.WithStack(err)
	}

	return errors.WithStack(&RefreshError{Message: server.RefreshError})
}

// scrub removes a secret from a text, in case a server echoed it back.
func scrub(text, secret string) string {
	if secret == "" {
		return text
	}

	return strings.ReplaceAll(text, secret, "[secret]")
}

// ApproveTool approves a tool as the administrator saw it: the fingerprint
// of the page must still be the one of the tool. It sets the effect and the
// imposed arguments at once.
func (m *MCP) ApproveTool(ctx context.Context, serverID, name, fingerprint, effect string, imposed map[string]string) error {
	tool, err := m.Store.GetMCPTool(ctx, serverID, name)
	if err != nil {
		return errors.WithStack(err)
	}

	switch {
	case tool.Fingerprint != fingerprint:
		return invalid("La définition de l'outil a changé entre-temps. Relisez-la avant de l'approuver.")
	case !tool.Listed:
		return invalid("Le serveur ne propose plus cet outil.")
	case tool.Invalid != "":
		return invalid("Cet outil ne peut pas être approuvé : %s", tool.Invalid)
	case effect != "" && effect != EffectRead && effect != EffectTransmit && effect != EffectModify:
		return invalid("Effet inconnu.")
	}

	properties := inputProperties(tool.Definition.Input)

	for argument, template := range imposed {
		if _, ok := properties[argument]; !ok {
			return invalid("L'outil n'a pas d'argument « %s ».", argument)
		}

		names, err := TemplateVariablesOf(template)
		if err != nil || slices.ContainsFunc(names, secretVariable) {
			return invalid("La valeur imposée à « %s » est refusée : variable inconnue, accolades incomplètes, {{secret}} ou {{user.key}}.", argument)
		}

		// A value without variable is known now: it must fit the type of
		// the argument, or every call would be refused.
		kind := propertyType(properties[argument])

		switch {
		case kind == "object" || kind == "array" || kind == "null":
			return invalid("L'argument « %s » est de type %s : seul un texte, un nombre ou un booléen peut être imposé.", argument, kind)
		case len(names) == 0:
			if _, err := imposedValue(kind, template); err != nil {
				return invalid("La valeur imposée à « %s » n'est pas de type %s.", argument, kind)
			}
		}
	}

	if len(imposed) == 0 {
		imposed = nil
	}

	definition := tool.Definition
	tool.Approved, tool.ApprovedFingerprint = &definition, tool.Fingerprint
	tool.Effect, tool.Imposed, tool.UpdatedAt = effect, imposed, m.now()

	return errors.WithStack(m.Store.SaveMCPTool(ctx, tool))
}

// SuspendTool withdraws the approval of a tool.
func (m *MCP) SuspendTool(ctx context.Context, serverID, name string) error {
	tool, err := m.Store.GetMCPTool(ctx, serverID, name)
	if err != nil {
		return errors.WithStack(err)
	}

	tool.Approved, tool.ApprovedFingerprint, tool.UpdatedAt = nil, "", m.now()

	return errors.WithStack(m.Store.SaveMCPTool(ctx, tool))
}

func inputProperties(input string) map[string]any {
	var doc map[string]any
	_ = json.Unmarshal([]byte(input), &doc)

	properties, _ := doc["properties"].(map[string]any)

	return properties
}

// modelSchema is the input schema without the imposed arguments: the model
// cannot see them, let alone set them.
func modelSchema(input string, imposed map[string]string) map[string]any {
	var doc map[string]any
	if err := json.Unmarshal([]byte(input), &doc); err != nil || doc == nil {
		doc = map[string]any{"type": "object"}
	}

	if len(imposed) == 0 {
		return doc
	}

	if properties, ok := doc["properties"].(map[string]any); ok {
		kept := map[string]any{}
		for name, property := range properties {
			if _, bound := imposed[name]; !bound {
				kept[name] = property
			}
		}

		doc["properties"] = kept
	}

	if required, ok := doc["required"].([]any); ok {
		kept := []any{}
		for _, name := range required {
			if _, bound := imposed[fmt.Sprint(name)]; !bound {
				kept = append(kept, name)
			}
		}

		doc["required"] = kept
	}

	return doc
}

func effectsOf(effect string) []string {
	if effect == "" {
		// Not classified is the most cautious class: a person confirms
		// each call.
		return []string{EffectModify}
	}

	return []string{effect}
}

func origin(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return raw
	}

	return parsed.Scheme + "://" + parsed.Host
}

// Tools lists the tools that may be offered: those of enabled servers,
// approved as they are now. A tool of a server in a personal mode for which
// the principal holds no credential is marked Unlinked.
func (m *MCP) Tools(ctx context.Context, principal *Principal) ([]RemoteTool, error) {
	servers, err := m.Store.ListMCPServers(ctx)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	enabled := map[string]model.MCPServer{}

	for _, server := range servers {
		if server.Enabled {
			enabled[server.ID] = server
		}
	}

	if len(enabled) == 0 {
		return nil, nil
	}

	tools, err := m.Store.ListMCPTools(ctx, "")
	if err != nil {
		return nil, errors.WithStack(err)
	}

	held, err := m.held(ctx, principal)
	if err != nil {
		return nil, err
	}

	var out []RemoteTool

	for _, tool := range tools {
		server, ok := enabled[tool.ServerID]
		if !ok || !tool.Active() {
			continue
		}

		out = append(out, RemoteTool{
			Name: server.ID + "." + tool.Name, Plugin: server.ID, Source: SourceMCP, Label: server.Label,
			Description: tool.Approved.Description, Input: modelSchema(tool.Approved.Input, tool.Imposed),
			Effects: effectsOf(tool.Effect), Destinations: []string{origin(server.URL)},
			Unlinked: server.AuthMode.Personal() && held[server.ID] != server.AuthMode,
		})
	}

	return out, nil
}

// held gives, by server, the mode of the credential the principal holds.
func (m *MCP) held(ctx context.Context, principal *Principal) (map[string]model.MCPAuthMode, error) {
	held := map[string]model.MCPAuthMode{}

	if principal == nil || principal.User == nil {
		return held, nil
	}

	credentials, err := m.Store.ListMCPCredentials(ctx, principal.User.ID)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	for _, credential := range credentials {
		held[credential.ServerID] = credential.Mode
	}

	return held, nil
}

// MCPCall is one call of a tool of an MCP server.
type MCPCall struct {
	// Tool is the qualified identifier, server.tool.
	Tool          string
	Arguments     json.RawMessage
	CorrelationID string
	Principal     *Principal
	Workspace     *model.Workspace
}

func identityValues(principal *Principal, workspace *model.Workspace, callID string) TemplateValues {
	values := TemplateValues{VarCallID: callID}

	if principal != nil && principal.User != nil {
		values[VarUserID], values[VarUserEmail], values[VarUserName] = principal.User.ID, principal.User.Email, principal.User.DisplayName
		values[VarUserRole] = principal.Role
	}

	if workspace != nil {
		values[VarWorkspaceID], values[VarWorkspaceName] = workspace.ID, workspace.Name
	}

	return values
}

// endpoint renders the headers of a request for a principal. It returns the
// secret too, for the caller to scrub it from what it logs. In a personal
// mode, the credential is the one of the principal and nobody else's: its
// absence is an MCPReauthError.
func (m *MCP) endpoint(ctx context.Context, server *model.MCPServer, principal *Principal, values TemplateValues) (port.MCPEndpoint, string, error) {
	endpoint := port.MCPEndpoint{URL: server.URL, Headers: map[string]string{}}

	var secret string

	rendered := TemplateValues{}
	for name, value := range values {
		rendered[name] = value
	}

	switch server.AuthMode {
	case model.MCPAuthStatic:
		value, err := m.Secrets.Resolve(ctx, server.SecretRef)
		if err != nil {
			return endpoint, "", errors.WithStack(err)
		}

		secret = value
		rendered[VarSecret] = secret
	case model.MCPAuthUserKey, model.MCPAuthOAuthUser:
		value, err := m.credential(ctx, principal, server)
		if err != nil {
			return endpoint, "", err
		}

		secret = value

		if server.AuthMode == model.MCPAuthUserKey {
			rendered[VarUserKey] = secret
		} else {
			if !headerSafe(secret) {
				return endpoint, secret, errors.Wrap(ErrTemplate, "the access token holds a character a header cannot carry")
			}

			endpoint.Headers["Authorization"] = "Bearer " + secret
		}
	}

	for _, header := range server.Headers {
		value, err := renderHeader(header.Value, rendered)
		if err != nil {
			return endpoint, secret, err
		}

		endpoint.Headers[header.Name] = value
	}

	return endpoint, secret, nil
}

// Invoke calls a tool of an MCP server. It loads the server and the tool
// again: a tool suspended or a server turned off since the catalog was
// built is not called.
func (m *MCP) Invoke(ctx context.Context, call MCPCall) (*RemoteResult, error) {
	serverID, name, _ := strings.Cut(call.Tool, ".")

	server, err := m.Store.GetMCPServer(ctx, serverID)
	if err != nil || !server.Enabled {
		return nil, errors.WithStack(&RemoteFailure{Kind: RemoteUnavailable})
	}

	tool, err := m.Store.GetMCPTool(ctx, serverID, name)
	if err != nil || !tool.Active() {
		return nil, errors.WithStack(&RemoteFailure{Kind: RemoteUnavailable})
	}

	values := identityValues(call.Principal, call.Workspace, call.CorrelationID)

	arguments, err := imposeArguments(call.Arguments, tool.Imposed, inputProperties(tool.Approved.Input), values)
	if err != nil {
		return nil, errors.WithStack(&RemoteFailure{Kind: RemoteInvalid, Detail: "the arguments must be one JSON object"})
	}

	if err := schema.Validate([]byte(tool.Approved.Input), arguments); err != nil {
		return nil, errors.WithStack(&RemoteFailure{Kind: RemoteInvalid, Detail: strings.TrimPrefix(err.Error(), schema.ErrInvalid.Error()+": ")})
	}

	endpoint, secret, err := m.endpoint(ctx, server, call.Principal, values)

	var reauth *MCPReauthError
	if errors.As(err, &reauth) {
		return nil, errors.WithStack(&RemoteFailure{Kind: RemoteReauth, Detail: reauth.Detail()})
	}

	if err != nil {
		incident := uuid.NewString()
		m.logger().ErrorContext(ctx, "mcp server unusable", slog.String("server", server.ID), slog.String("incident", incident),
			slog.String("error", scrub(err.Error(), secret)))

		return nil, errors.WithStack(&RemoteFailure{Kind: RemoteUnavailable, IncidentID: incident})
	}

	callCtx, cancel := context.WithTimeout(ctx, m.timeout())
	defer cancel()

	result, err := m.Client.CallTool(callCtx, endpoint, tool.Name, arguments)
	if err != nil {
		return nil, m.failure(ctx, callCtx, server, call.CorrelationID, err, secret)
	}

	return convertResult(tool.Name, result)
}

func (m *MCP) failure(ctx, callCtx context.Context, server *model.MCPServer, correlation string, err error, secret string) error {
	var mcpErr *port.MCPError
	if !errors.As(err, &mcpErr) {
		mcpErr = &port.MCPError{Kind: port.MCPProtocol, Detail: err.Error()}
	}

	failure := &RemoteFailure{}

	switch {
	case ctx.Err() != nil:
		failure.Kind = RemoteCancelled
	case mcpErr.Kind == port.MCPUnauthorized && server.AuthMode.Personal():
		// The credential of the user was refused. No other one is tried.
		failure.Kind, failure.Detail = RemoteReauth, (&MCPReauthError{Server: server, Refused: true}).Detail()
	case mcpErr.Kind == port.MCPUnreachable, mcpErr.Kind == port.MCPUnauthorized:
		failure.Kind = RemoteUnavailable
	case mcpErr.Kind == port.MCPTooLarge, mcpErr.Kind == port.MCPTimeout, callCtx.Err() != nil:
		failure.Kind = RemoteBudget
	case mcpErr.Kind == port.MCPCancelled:
		failure.Kind = RemoteCancelled
	default:
		failure.Kind, failure.IncidentID = RemoteCrashed, uuid.NewString()
	}

	m.logger().WarnContext(ctx, "mcp call failed", slog.String("server", server.ID), slog.String("correlation", correlation),
		slog.String("kind", string(failure.Kind)), slog.String("incident", failure.IncidentID), slog.String("error", scrub(mcpErr.Error(), secret)))

	return errors.WithStack(failure)
}

// imposeArguments sets the imposed arguments over what the model gave.
func imposeArguments(raw json.RawMessage, imposed map[string]string, properties map[string]any, values TemplateValues) (json.RawMessage, error) {
	arguments := map[string]any{}

	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &arguments); err != nil || arguments == nil {
			return nil, errors.New("arguments are not an object")
		}
	}

	if len(imposed) == 0 {
		out, err := json.Marshal(arguments)

		return out, errors.WithStack(err)
	}

	for name, template := range imposed {
		// A value that does not fit stays a text: the schema refuses it
		// with a message that names the argument.
		rendered := renderTemplate(template, values)
		if value, err := imposedValue(propertyType(properties[name]), rendered); err == nil {
			arguments[name] = value
		} else {
			arguments[name] = rendered
		}
	}

	out, err := json.Marshal(arguments)

	return out, errors.WithStack(err)
}

// propertyType returns the JSON Schema type of a property, empty when it
// declares none or several.
func propertyType(property any) string {
	object, _ := property.(map[string]any)
	kind, _ := object["type"].(string)

	return kind
}

// imposedValue gives a rendered template the type of its argument: a
// template only writes text, and the schema does not convert.
func imposedValue(kind, rendered string) (any, error) {
	switch kind {
	case "integer":
		value, err := strconv.ParseInt(strings.TrimSpace(rendered), 10, 64)

		return value, errors.WithStack(err)
	case "number":
		value, err := strconv.ParseFloat(strings.TrimSpace(rendered), 64)

		return value, errors.WithStack(err)
	case "boolean":
		value, err := strconv.ParseBool(strings.TrimSpace(rendered))

		return value, errors.WithStack(err)
	default:
		return rendered, nil
	}
}

// maxErrorDetail bounds what a tool error shows the model.
const maxErrorDetail = 4 << 10

// convertResult turns what the server answered into a result of a server
// tool: text and structured content as the content, binary content as
// produced files.
func convertResult(tool string, result *port.MCPCallResult) (*RemoteResult, error) {
	var (
		texts []string
		files []ProducedFile
	)

	for _, content := range result.Content {
		switch {
		case content.Type == "text" || (content.Type == "resource" && content.Data == nil):
			if content.Text != "" {
				texts = append(texts, content.Text)
			}
		case content.Type == "resource_link":
			texts = append(texts, fmt.Sprintf("[resource %s: %s]", content.Name, content.URI))
		case len(content.Data) > 0:
			files = append(files, ProducedFile{Name: fileName(tool, len(files)+1, content), MediaType: mediaType(content.MIMEType), Data: content.Data})
		}
	}

	text := strings.Join(texts, "\n")
	if text == "" && len(result.Structured) > 0 && string(result.Structured) != "null" {
		text = string(result.Structured)
	}

	if result.IsError {
		if text == "" {
			text = "the tool reported an error without a message"
		}

		if len(text) > maxErrorDetail {
			text = strings.ToValidUTF8(text[:maxErrorDetail], "") + "…"
		}

		return nil, errors.WithStack(&RemoteFailure{Kind: RemoteFailed, Detail: text})
	}

	return &RemoteResult{Content: text, Files: files}, nil
}

func mediaType(value string) string {
	if parsed, _, err := mime.ParseMediaType(value); err == nil && strings.Contains(parsed, "/") {
		return parsed
	}

	return "application/octet-stream"
}

// fileName names a produced file after the tool. A name the server gives is
// not used: it would choose where the user is offered to save it.
func fileName(tool string, n int, content port.MCPContent) string {
	ext := ".bin"
	if exts, _ := mime.ExtensionsByType(mediaType(content.MIMEType)); len(exts) > 0 {
		ext = exts[0]
	}

	return fmt.Sprintf("%s-%d%s", tool, n, ext)
}
