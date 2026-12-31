package service

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
	"golang.org/x/sync/errgroup"
)

// GoogleDriveKind is the kind of the read-only locations on Google Drive.
const GoogleDriveKind = "google-drive"

// What lightness may ask of the Drive of a user. The files a user puts in the
// folder of a workspace are not those lightness made: the narrower drive.file
// would hide them.
const (
	googleDriveRead  = "https://www.googleapis.com/auth/drive.readonly"
	googleDriveWrite = "https://www.googleapis.com/auth/drive"
)

// GoogleEndpoints are the addresses of Google. Tests give others.
type GoogleEndpoints struct {
	AuthURL  string
	TokenURL string
	// DriveURL is the Drive API, and UploadURL the one of its contents.
	DriveURL, UploadURL string
}

// DefaultGoogleEndpoints are the public addresses of Google.
var DefaultGoogleEndpoints = GoogleEndpoints{
	AuthURL:  "https://accounts.google.com/o/oauth2/v2/auth",
	TokenURL: "https://oauth2.googleapis.com/token",
	DriveURL: "https://www.googleapis.com/drive/v3", UploadURL: "https://www.googleapis.com/upload/drive/v3",
}

// GoogleClient is the OAuth client an administrator declared at Google.
type GoogleClient struct {
	ID string `json:"id"`
	// SecretRef is a reference to its secret, or the secret itself, sealed.
	SecretRef string `json:"secret_ref"`
}

// GoogleDriveStore is what GoogleDrive needs of the store, besides the
// credentials, which go through MCP.
type GoogleDriveStore interface {
	InstanceSetting(ctx context.Context, key string) (string, error)
	SaveInstanceSetting(ctx context.Context, key, value string) error
	DeleteReadLocationsOfKind(ctx context.Context, ownerID, kind string) (int, error)
	ListUserStorages(ctx context.Context, ownerID string) ([]model.StorageLocation, error)
	ListServerCredentials(ctx context.Context, serverID string) ([]model.MCPCredential, error)
}

// ErrGoogleDriveOff means that no administrator declared a client.
var ErrGoogleDriveOff = errors.New("google drive is not configured")

// ErrGoogleDriveScope means that the user did not let lightness read their
// files, on the page of Google.
var ErrGoogleDriveScope = errors.New("google drive: the right to read was not granted")

// GoogleDrive links the Google accounts of the users, for their locations on
// Drive. The tokens are kept as those of an MCP server in the oauth_user mode,
// under an identifier no server has: the flow, the sealing and the renewal are
// the same.
type GoogleDrive struct {
	Store GoogleDriveStore
	// MCP runs the flow, and seals, keeps and renews the tokens.
	MCP       *MCP
	Objects   *PluginObjects
	Endpoints GoogleEndpoints
	// HTTP sends the requests to Drive.
	HTTP *http.Client
	// Revoke gives a token back to Google. Nil, it stays valid there.
	Revoke func(ctx context.Context, token string) error
}

// Client returns the client of the instance, or ErrGoogleDriveOff.
func (g *GoogleDrive) Client(ctx context.Context) (GoogleClient, error) {
	value, err := g.Store.InstanceSetting(ctx, model.SettingGoogleClient)
	if err != nil {
		return GoogleClient{}, errors.WithStack(err)
	}

	var client GoogleClient
	if value != "" {
		if err := json.Unmarshal([]byte(value), &client); err != nil {
			return GoogleClient{}, errors.WithStack(err)
		}
	}
	if client.ID == "" {
		return GoogleClient{}, errors.WithStack(ErrGoogleDriveOff)
	}

	return client, nil
}

// SaveClient replaces the client of the instance. The tokens of another client
// are of no use to it: the users link their account again.
func (g *GoogleDrive) SaveClient(ctx context.Context, client GoogleClient) error {
	previous, err := g.Client(ctx)
	if err != nil && !errors.Is(err, ErrGoogleDriveOff) {
		return err
	}

	value, err := json.Marshal(client)
	if err != nil {
		return errors.WithStack(err)
	}
	if err := g.Store.SaveInstanceSetting(ctx, model.SettingGoogleClient, string(value)); err != nil {
		return errors.WithStack(err)
	}

	if previous.ID != "" && previous.ID != client.ID {
		return g.takeAll(ctx)
	}

	return nil
}

// RemoveClient takes Google Drive away from the instance: the tokens go, and
// the locations with what the plugins kept of them.
func (g *GoogleDrive) RemoveClient(ctx context.Context) error {
	if err := g.Store.SaveInstanceSetting(ctx, model.SettingGoogleClient, ""); err != nil {
		return errors.WithStack(err)
	}
	if err := g.takeAll(ctx); err != nil {
		return err
	}

	return g.forget(ctx, "")
}

// server describes Google as a server of the catalog, for the OAuth flow.
func (g *GoogleDrive) server(ctx context.Context, scope string) (*model.MCPServer, error) {
	client, err := g.Client(ctx)
	if err != nil {
		return nil, err
	}

	server := &model.MCPServer{
		ID: model.GoogleDriveServer, Label: "Google Drive", URL: g.Endpoints.DriveURL, AuthMode: model.MCPAuthOAuthUser, Enabled: true,
	}
	server.OAuth.AuthURL, server.OAuth.TokenURL = g.Endpoints.AuthURL, g.Endpoints.TokenURL
	server.OAuth.ClientID, server.OAuth.ClientSecretRef = client.ID, client.SecretRef
	server.OAuth.Scopes = []string{scope}

	return server, nil
}

// DriveAccess is what a user lets lightness do in their Drive.
type DriveAccess struct {
	Linked bool
	// Write lets them keep workspaces there.
	Write bool
}

// Access tells what a user lets lightness do.
func (g *GoogleDrive) Access(ctx context.Context, userID string) (DriveAccess, error) {
	stored, err := g.MCP.Store.GetMCPCredential(ctx, userID, model.GoogleDriveServer)
	if errors.Is(err, port.ErrNotFound) {
		return DriveAccess{}, nil
	}
	if err != nil {
		return DriveAccess{}, errors.WithStack(err)
	}

	return DriveAccess{Linked: true, Write: grants(stored.Scope, googleDriveWrite)}, nil
}

// grants tells whether a list of scopes holds one, or a wider one.
func grants(scopes, wanted string) bool {
	list := strings.Fields(scopes)

	return slices.Contains(list, wanted) || slices.Contains(list, googleDriveWrite)
}

// RequireWrite returns port.ErrAccountNotLinked for a user who did not let
// lightness write.
func (g *GoogleDrive) RequireWrite(ctx context.Context, userID string) error {
	access, err := g.Access(ctx, userID)
	if err != nil {
		return err
	}
	if !access.Write {
		return errors.WithStack(port.ErrAccountNotLinked)
	}

	return nil
}

// keepsWorkspaces tells whether a user has a location for workspaces there.
func (g *GoogleDrive) keepsWorkspaces(ctx context.Context, userID string) (bool, error) {
	locations, err := g.Store.ListUserStorages(ctx, userID)

	return slices.ContainsFunc(locations, func(l model.StorageLocation) bool { return l.Kind == GoogleDriveKind }), errors.WithStack(err)
}

// Begin returns the page of Google where the principal links their account, to
// read or to write too. A user whose workspaces are there needs both.
func (g *GoogleDrive) Begin(ctx context.Context, principal *Principal, write bool, redirectURL string) (string, error) {
	if !write {
		var err error
		if write, err = g.keepsWorkspaces(ctx, principal.User.ID); err != nil {
			return "", err
		}
	}

	scope := googleDriveRead
	if write {
		scope = googleDriveWrite
	}
	server, err := g.server(ctx, scope)
	if err != nil {
		return "", err
	}

	return g.MCP.begin(ctx, principal, server, redirectURL)
}

// Complete ends the flow Begin started, in the same session. Write tells what
// the flow asked for, even when it fails.
func (g *GoogleDrive) Complete(ctx context.Context, principal *Principal, state, code, redirectURL string) (write bool, err error) {
	flow, err := g.MCP.endFlow(principal, model.GoogleDriveServer, state)
	if err != nil {
		return false, err
	}
	scope := flow.scopes[0]
	write = scope == googleDriveWrite

	server, err := g.server(ctx, scope)
	if err != nil {
		return write, err
	}

	token, err := g.MCP.exchange(ctx, server, flow.verifier, code, redirectURL)
	if err != nil {
		return write, err
	}

	// The user may untick a right on the page of Google.
	token.Scope = cmp.Or(token.Scope, scope)
	if !grants(token.Scope, scope) {
		// This token is not kept. Google takes back everything a user granted
		// at once: with an account linked before, it would end that one too.
		switch access, err := g.Access(ctx, principal.User.ID); {
		case err != nil:
			slog.WarnContext(ctx, "a google token was not revoked: the account linked before is unknown", slog.Any("error", err))
		case !access.Linked:
			g.revoke(ctx, token.AccessToken)
		}

		return write, errors.WithStack(ErrGoogleDriveScope)
	}

	if err := g.MCP.link(ctx, principal, server, token); err != nil {
		return write, err
	}

	// The locations that waited for the account answer again.
	g.Objects.ChangedOwner(principal.User.ID)

	return write, nil
}

// Unlink forgets the account of the principal, with their locations on Drive
// and what the plugins kept of them: Google asks for no less.
func (g *GoogleDrive) Unlink(ctx context.Context, principal *Principal) error {
	stored, err := g.take(ctx, principal.User.ID)
	if err != nil {
		return err
	}

	if stored != nil {
		g.giveBack(ctx, stored)
	}

	return g.forget(ctx, principal.User.ID)
}

// take deletes the tokens of a user and returns them, or nil. A renewal under
// way ends first: it would write them again.
func (g *GoogleDrive) take(ctx context.Context, userID string) (*model.MCPCredential, error) {
	lock := g.MCP.renewLock(userID, model.GoogleDriveServer)
	lock.Lock()
	defer lock.Unlock()

	stored, err := g.MCP.Store.GetMCPCredential(ctx, userID, model.GoogleDriveServer)
	if errors.Is(err, port.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.WithStack(err)
	}

	return stored, errors.WithStack(g.MCP.Store.DeleteMCPCredential(ctx, userID, model.GoogleDriveServer))
}

const (
	// revokeAllTimeout bounds the wait of an administrator while Google takes
	// the tokens of everybody back, revokeAllAtOnce at a time.
	revokeAllTimeout = 20 * time.Second
	revokeAllAtOnce  = 8
)

// takeAll deletes the tokens of every user, and gives them back to Google. Each
// is read and deleted together: none goes away without being given back.
func (g *GoogleDrive) takeAll(ctx context.Context) error {
	credentials, err := g.Store.ListServerCredentials(ctx, model.GoogleDriveServer)
	if err != nil {
		return errors.WithStack(err)
	}

	// Leaving the page does not stop this halfway.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), revokeAllTimeout)
	defer cancel()

	var (
		group errgroup.Group
		// The first user whose tokens stay: the others go all the same.
		failed error
	)
	group.SetLimit(revokeAllAtOnce)
	for _, credential := range credentials {
		stored, err := g.take(ctx, credential.UserID)
		if err != nil {
			failed = cmp.Or(failed, err)

			continue
		}
		if stored != nil {
			group.Go(func() error {
				g.giveBack(ctx, stored)

				return nil
			})
		}
	}

	_ = group.Wait()

	return failed
}

// giveBack revokes the refresh token of a credential, and its access tokens
// with it.
func (g *GoogleDrive) giveBack(ctx context.Context, credential *model.MCPCredential) {
	if g.MCP.Sealer == nil {
		return
	}
	if refresh, err := g.MCP.Sealer.Open(ctx, credential.RefreshToken); err == nil && refresh != "" {
		g.revoke(ctx, refresh)
	}
}

// forget removes the locations of a user, or of everybody. The objects that
// name one are no longer valid: the next job of their plugin leaves them out,
// and deletes its index.
func (g *GoogleDrive) forget(ctx context.Context, ownerID string) error {
	removed, err := g.Store.DeleteReadLocationsOfKind(ctx, ownerID, GoogleDriveKind)
	if err != nil {
		return errors.WithStack(err)
	}
	if removed > 0 {
		g.Objects.ChangedOwner(ownerID)
	}

	return nil
}

func (g *GoogleDrive) revoke(ctx context.Context, token string) {
	if g.Revoke == nil {
		return
	}

	// Google may be out of reach: the user can still remove the access from
	// their account.
	if err := g.Revoke(ctx, token); err != nil {
		slog.WarnContext(ctx, "a google token was not revoked", slog.Any("error", err))
	}
}

// Token returns an access token of a user, renewed when it is about to expire.
func (g *GoogleDrive) Token(ctx context.Context, ownerID string) (string, error) {
	server, err := g.server(ctx, googleDriveRead)
	if err != nil {
		return "", err
	}

	before, _ := g.MCP.Store.GetMCPCredential(ctx, ownerID, model.GoogleDriveServer)

	token, err := g.MCP.credential(ctx, &Principal{User: &model.User{ID: ownerID}}, server)

	if reauth := (*MCPReauthError)(nil); errors.As(err, &reauth) && reauth.Expired && before != nil {
		// Google will not take this token again. Without it, the page of the
		// user offers to link the account.
		if err := g.drop(ctx, before); err != nil {
			return "", err
		}
	}

	return token, err
}

// drop deletes a credential, unless the user linked their account meanwhile.
func (g *GoogleDrive) drop(ctx context.Context, spent *model.MCPCredential) error {
	lock := g.MCP.renewLock(spent.UserID, model.GoogleDriveServer)
	lock.Lock()
	defer lock.Unlock()

	now, err := g.MCP.Store.GetMCPCredential(ctx, spent.UserID, model.GoogleDriveServer)
	if errors.Is(err, port.ErrNotFound) {
		return nil
	}
	if err != nil {
		return errors.WithStack(err)
	}
	if !bytes.Equal(now.RefreshToken, spent.RefreshToken) {
		return nil
	}

	return errors.WithStack(g.MCP.Store.DeleteMCPCredential(ctx, spent.UserID, model.GoogleDriveServer))
}

// Refused is the error of a token Drive refuses before it expires: the user
// took the access back.
func (g *GoogleDrive) Refused(ctx context.Context) error {
	server, err := g.server(ctx, googleDriveRead)
	if err != nil {
		return err
	}

	return errors.WithStack(&MCPReauthError{Server: server, Refused: true})
}
