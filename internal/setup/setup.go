// Package setup wires the configuration to concrete implementations.
package setup

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	gormstore "github.com/bornholm/lightness/internal/adapter/gorm"
	"github.com/bornholm/lightness/internal/adapter/gotenberg"
	"github.com/bornholm/lightness/internal/adapter/identity"
	llmadapter "github.com/bornholm/lightness/internal/adapter/llm"
	"github.com/bornholm/lightness/internal/adapter/netguard"
	"github.com/bornholm/lightness/internal/adapter/oauthflow"
	pluginadapter "github.com/bornholm/lightness/internal/adapter/plugin"
	"github.com/bornholm/lightness/internal/adapter/secret"
	"github.com/bornholm/lightness/internal/adapter/storage"
	"github.com/bornholm/lightness/internal/adapter/storage/gdrive"
	"github.com/bornholm/lightness/internal/adapter/storage/local"
	"github.com/bornholm/lightness/internal/adapter/storage/s3"
	"github.com/bornholm/lightness/internal/adapter/storage/webdav"
	"github.com/bornholm/lightness/internal/config"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/internal/defaults"
	"github.com/bornholm/lightness/internal/definitions"
	httpserver "github.com/bornholm/lightness/internal/http"
	mcpclient "github.com/bornholm/lightness/internal/mcp"
	supervisor "github.com/bornholm/lightness/internal/plugin"
	"github.com/bornholm/lightness/internal/sandbox"
	"github.com/pkg/errors"
)

// App is the assembled application.
type App struct {
	Store  *gormstore.Store
	Server *httpserver.Server
	// Plugins is nil when no plugin directory is configured.
	Plugins *supervisor.Supervisor
	// waitFolders waits for the writes to the folders under way.
	waitFolders func()
	// stopJobs stops the jobs of the plugins and waits for them.
	stopJobs func()
	// stopSteps ends the steps of the turns under way and waits for them.
	stopSteps func()
}

// UsePlugins gives the plugins of a supervisor to the server.
func UsePlugins(opts *httpserver.Options, plugins *supervisor.Supervisor) {
	remote := &pluginadapter.Remote{Supervisor: plugins}
	opts.Conversations.Remote = remote
	opts.PluginObjects.Plugins = remote.Plugins
	opts.PluginJobs.Runner = &pluginadapter.Jobs{Supervisor: plugins, Readers: opts.Storages, Log: slog.Default()}
}

// StartJobs runs the jobs of the plugins until the function it returns is
// called.
func StartJobs(jobs *service.PluginJobs) func() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() {
		defer close(done)
		jobs.Run(ctx)
	}()

	return func() {
		cancel()
		<-done
	}
}

// foldersGrace bounds the wait for the writes to the folders at shutdown:
// what is left catches up at the next start.
const foldersGrace = 30 * time.Second

// Close releases what the application holds.
func (a *App) Close() error {
	// The steps first: they read the tools of the plugins, and nothing the
	// jobs do waits for them.
	if a.stopSteps != nil {
		a.stopSteps()
	}

	if a.stopJobs != nil {
		a.stopJobs()
	}

	if a.waitFolders != nil {
		done := make(chan struct{})
		go func() {
			a.waitFolders()
			close(done)
		}()

		select {
		case <-done:
		case <-time.After(foldersGrace):
		}
	}

	if a.Plugins != nil {
		_ = a.Plugins.Close()
	}

	return errors.WithStack(a.Store.Close())
}

// Plugins starts the supervisor of the server plugins. A plugin that cannot
// be started is reported in the administration: it does not keep the server
// from starting.
func Plugins(ctx context.Context, conf config.Plugins) (*supervisor.Supervisor, error) {
	if conf.Dir == "" {
		return nil, nil
	}

	if conf.InsecureDev {
		slog.WarnContext(ctx, "server plugins run without isolation: LIGHTNESS_PLUGINS_INSECURE_DEV is set")
	}

	plugins := supervisor.New(supervisor.Options{Dir: conf.Dir, InsecureDev: conf.InsecureDev, Logger: slog.Default()})
	if err := plugins.Start(ctx); err != nil {
		return nil, errors.WithStack(err)
	}

	return plugins, nil
}

// Logger installs the default logger the configuration asks for.
func Logger(conf config.Logger) {
	var level slog.Level
	if err := level.UnmarshalText([]byte(conf.Level)); err != nil {
		level = slog.LevelInfo
	}

	opts := &slog.HandlerOptions{Level: level}

	var handler slog.Handler = slog.NewTextHandler(os.Stderr, opts)
	if strings.EqualFold(conf.Format, "json") {
		handler = slog.NewJSONHandler(os.Stderr, opts)
	}

	slog.SetDefault(slog.New(handler))
}

// IdentityProviders builds the sign-in providers of the configuration.
func IdentityProviders(ctx context.Context, conf *config.Config, secrets port.SecretResolver) ([]port.IdentityProvider, error) {
	providers := make([]port.IdentityProvider, 0, len(conf.IdentityProviders))

	for _, idp := range conf.IdentityProviders {
		var clientSecret string
		if idp.ClientSecretRef != "" {
			value, err := secrets.Resolve(ctx, idp.ClientSecretRef)
			if err != nil {
				return nil, errors.Wrapf(err, "identity provider %q", idp.Name)
			}
			clientSecret = value
		}

		switch idp.Type {
		case "github":
			providers = append(providers, identity.NewGitHub(identity.GitHubOptions{
				Name: idp.Name, Label: idp.Label, ClientID: idp.ClientID, ClientSecret: clientSecret,
			}))
		default:
			providers = append(providers, identity.NewOIDC(identity.OIDCOptions{
				Name: idp.Name, Label: idp.Label, Issuer: idp.Issuer,
				ClientID: idp.ClientID, ClientSecret: clientSecret, Scopes: idp.Scopes,
			}))
		}
	}

	return providers, nil
}

// New assembles the application from its configuration.
func New(ctx context.Context, conf *config.Config) (*App, error) {
	store, err := gormstore.Open(conf.Storage.DatabaseDSN)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	secrets := secret.Resolver{}

	idps, err := IdentityProviders(ctx, conf, secrets)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	opts := Options(conf, store, secrets, idps)

	if conf.DefaultExtensions {
		packages, err := defaults.Packages()
		if err != nil {
			return nil, err
		}

		if err := opts.Extensions.InstallDefaults(ctx, packages); err != nil {
			return nil, err
		}
	}

	// The directory of definitions is applied at start. A directory that
	// is wrong does not keep the instance down: it runs with what it had,
	// and the administration shows what to fix.
	if opts.Definitions.Configured() {
		outcome, err := opts.Definitions.Sync(ctx)

		switch {
		case err != nil:
			return nil, err
		case !outcome.OK:
			slog.ErrorContext(ctx, "the directory of definitions was not applied", slog.String("dir", conf.DefinitionsDir), slog.Any("problems", outcome.Problems))
		default:
			slog.InfoContext(ctx, "definitions applied", slog.String("dir", conf.DefinitionsDir),
				slog.Int("added", len(outcome.Added)), slog.Int("updated", len(outcome.Updated)), slog.Int("removed", len(outcome.Removed)))
		}
	}

	plugins, err := Plugins(ctx, conf.Plugins)
	if err != nil {
		return nil, err
	}

	if plugins != nil {
		UsePlugins(&opts, plugins)
	}

	app := &App{Store: store, Plugins: plugins, waitFolders: opts.Workspaces.StopFolders, stopSteps: opts.Conversations.StopSteps}

	// A write to the folder of a workspace that a restart cut short, or
	// that met an unreachable location, catches up.
	if err := opts.Workspaces.ResumeFolders(ctx); err != nil {
		slog.ErrorContext(ctx, "the folders of the workspaces were not caught up", slog.Any("error", err))
	}

	server, err := httpserver.New(opts)
	if err != nil {
		_ = app.Close()

		return nil, errors.WithStack(err)
	}

	app.Server = server

	if plugins != nil {
		app.stopJobs = StartJobs(opts.PluginJobs)
	}

	return app, nil
}

// Storages returns the factory of every storage connector lightness ships.
// Personal locations open their secrets with the token encryption key and
// connect through the network guard.
func Storages(conf *config.Config, secrets port.SecretResolver) *storage.Factory {
	factory := storage.NewFactory(secrets, local.Definition(), s3.Definition(), webdav.Definition())
	factory.Sealer = &secret.Sealer{Secrets: secrets, KeyRef: conf.TokenEncryptionKeyRef}
	factory.Network = &netguard.Guard{AllowedHosts: conf.UserStorage.AllowedHosts}

	return factory
}

// PersonalKinds describes the connectors a user may pick, for the service.
func PersonalKinds(factory *storage.Factory) []service.StorageKind {
	return personalKinds(factory, false)
}

// personalKinds gives the fields their label in a read-only location when read
// is set.
func personalKinds(factory *storage.Factory, read bool) []service.StorageKind {
	kinds := []service.StorageKind{}

	for _, kind := range factory.PersonalKinds() {
		fields := []service.StorageField{}
		for _, field := range kind.PersonalFields() {
			if read && field.ReadLabel != "" {
				field.Label = field.ReadLabel
			}
			fields = append(fields, service.StorageField{Key: field.Key, Label: field.Label, Secret: field.Secret, Required: field.Required})
		}

		kinds = append(kinds, service.StorageKind{Name: kind.Name, Fields: fields})
	}

	for _, kind := range factory.Accounts {
		declared := kind.StorageFields
		if read {
			declared = kind.Fields
		} else if kind.Open == nil {
			continue
		}

		fields := []service.StorageField{}
		for _, field := range declared {
			fields = append(fields, service.StorageField{Key: field.Key, Label: field.Label, Required: field.Required})
		}
		kinds = append(kinds, service.StorageKind{Name: kind.Name, Fields: fields, Account: true})
	}

	return kinds
}

// GoogleDrive links the Google accounts of the users, and reaches Google
// through a network guard.
func GoogleDrive(conf *config.Config, store *gormstore.Store, mcp *service.MCP, objects *service.PluginObjects) *service.GoogleDrive {
	guard := &netguard.Guard{AllowedHosts: conf.MCP.AllowedHosts, PlainHTTP: true}

	return &service.GoogleDrive{
		Store: store, MCP: mcp, Objects: objects, Endpoints: service.DefaultGoogleEndpoints,
		HTTP:   guard.Client(),
		Revoke: oauthflow.Flow{HTTP: guard.Client()}.Revoker("https://oauth2.googleapis.com/revoke"),
	}
}

// catalogSecrets resolves the secrets of the LLM providers and of the MCP
// servers: a reference, or a secret an administrator typed.
func catalogSecrets(conf *config.Config, secrets port.SecretResolver) *secret.References {
	return &secret.References{Resolver: secrets, Sealer: &secret.Sealer{Secrets: secrets, KeyRef: conf.TokenEncryptionKeyRef}}
}

// MCP builds the catalog of the remote MCP servers. Their requests, and
// those to the token endpoints of the oauth_user mode, go through a network
// guard: the addresses inside the network of the server are refused, except
// the hosts of LIGHTNESS_MCP_ALLOWED_HOSTS, which alone may be reached over
// plain HTTP. The credentials users give are sealed with the token
// encryption key.
func MCP(conf *config.Config, store *gormstore.Store, secrets port.SecretResolver) *service.MCP {
	references := catalogSecrets(conf, secrets)
	guard := &netguard.Guard{AllowedHosts: conf.MCP.AllowedHosts, PlainHTTP: true}

	return &service.MCP{
		Store:        store,
		Client:       &mcpclient.Client{HTTP: guard.Client()},
		Secrets:      references,
		Sealer:       references.Sealer,
		OAuth:        &oauthflow.Client{Flow: oauthflow.Flow{HTTP: guard.Client()}, Secrets: references},
		AllowedHosts: conf.MCP.AllowedHosts,
	}
}

// DriveKind is the connector to the Drive of the users.
func DriveKind(drive *service.GoogleDrive) storage.AccountKind {
	return gdrive.Definition(func(ownerID string) gdrive.Account {
		return gdrive.Account{
			Client: drive.HTTP, URL: drive.Endpoints.DriveURL, UploadURL: drive.Endpoints.UploadURL, Refused: drive.Refused,
			Token: func(ctx context.Context) (string, error) { return drive.Token(ctx, ownerID) },
		}
	}, drive.RequireWrite)
}

// Maintenance opens what the maintenance commands (backup, restore, verify)
// need, without the identity providers and the HTTP server they do not
// use. The caller closes the store.
func Maintenance(conf *config.Config) (*gormstore.Store, *storage.Factory, error) {
	store, err := gormstore.Open(conf.Storage.DatabaseDSN)
	if err != nil {
		return nil, nil, errors.WithStack(err)
	}

	// Personal locations may be on the Drive of a user, which verify reads.
	storages := Storages(conf, secret.Resolver{})
	drive := GoogleDrive(conf, store, MCP(conf, store, secret.Resolver{}), &service.PluginObjects{Store: store, Locations: store})
	storages.Accounts = append(storages.Accounts, DriveKind(drive))

	return store, storages, nil
}

// Options builds the server options on a store. Tests call it with their own
// identity providers.
func Options(conf *config.Config, store *gormstore.Store, secrets port.SecretResolver, idps []port.IdentityProvider) httpserver.Options {
	access := &service.Access{
		Identities:      store,
		Policies:        store,
		BootstrapAdmins: conf.BootstrapAdmins,
		SessionTTL:      conf.Session.TTL,
	}

	// The secrets of the catalogs may be sealed, the ones of the
	// configuration are not.
	references := catalogSecrets(conf, secrets)

	tokens := &llmadapter.UserTokens{Store: store, Secrets: references, KeyRef: conf.TokenEncryptionKeyRef}

	llm := &service.LLM{Store: store, Secrets: references, Tokens: tokens, Clients: llmadapter.Factory{}, Discovery: llmadapter.Discovery{}}

	storages := Storages(conf, secrets)

	workspaces := &service.Workspaces{
		Store:      store,
		Connectors: storages,
		Dependencies: map[model.ResourceKind]service.DependencyChecker{
			model.ResourceModel: llm.Available,
			// The core tools always exist. Extension and server tools
			// join this check with the phase that brings them.
			model.ResourceTool: func(_ context.Context, _ *service.Principal, id string) (bool, error) {
				return slices.Contains(model.CoreTools, id), nil
			},
		},
	}

	workspaces.OnDelete = func(ctx context.Context, workspaceID string) error {
		// The links go first: they are what others still see.
		if err := store.DeleteWorkspaceShares(ctx, workspaceID); err != nil {
			return err
		}

		return store.DeleteConversation(ctx, workspaceID)
	}

	onboarding := &service.Onboarding{Store: store}
	workspaces.Onboarding = onboarding

	skills := &service.Skills{Store: store, Workspaces: workspaces}

	extensions := &service.Extensions{Store: store}

	workspaces.Dependencies[model.ResourceExtension] = func(ctx context.Context, _ *service.Principal, id string) (bool, error) {
		extension, err := store.GetExtension(ctx, id)
		if errors.Is(err, port.ErrNotFound) {
			return false, nil
		}
		if err != nil {
			return false, errors.WithStack(err)
		}

		return extension.Status == model.ExtensionApproved, nil
	}

	mcp := MCP(conf, store, secrets)

	modules := &service.ShellModules{Store: store, CommandTaken: sandbox.CommandTaken}

	conversations := &service.Conversations{
		Store:        store,
		Workspaces:   workspaces,
		LLM:          llm,
		Skills:       skills,
		Extensions:   extensions,
		ServerTools:  []service.ServerTool{service.LoadSkillTool{Skills: skills}},
		MCP:          mcp,
		CommandTaken: sandbox.CommandTaken,
		BaseCommands: sandbox.Commands,
		Modules:      modules,
		Audit:        store,
	}

	// An MCP server cannot take the name of a command of the shell, nor
	// the one of a plugin or of the namespace of its tools.
	mcp.Taken = func(name string) bool {
		if sandbox.CommandTaken(name) || name == "render" {
			return true
		}

		if conversations.Remote == nil {
			return false
		}

		for _, plugin := range conversations.Remote.Plugins() {
			if plugin.ID == name {
				return true
			}

			for _, tool := range plugin.Tools {
				if namespace, _, _ := strings.Cut(tool.Name, "."); namespace == name {
					return true
				}
			}
		}

		return false
	}

	previews := &service.Previews{Access: access, Workspaces: workspaces, Extensions: extensions}

	renders := &service.Renders{Previews: previews, Workspaces: workspaces, Timeout: conf.Render.Timeout}
	if conf.Render.URL != "" {
		renders.Renderer = &gotenberg.Client{URL: conf.Render.URL, Client: &http.Client{}}
		renders.CallbackURL = conf.Render.CallbackURL

		if renders.CallbackURL == "" {
			renders.CallbackURL = conf.HTTP.BaseURL
		}
	}

	// render.pdf, offered once a rendering service is configured.
	conversations.Instance = service.RenderTools{Renders: renders}

	objects := &service.PluginObjects{Store: store, Locations: store, Principals: access.PrincipalFor}
	drive := GoogleDrive(conf, store, mcp, objects)
	storages.Accounts = append(storages.Accounts, DriveKind(drive))
	personal := &service.PersonalStorages{
		Store:      store,
		Connectors: storages,
		Sealer:     storages.Sealer,
		Kinds:      PersonalKinds(storages),
		Prepare:    storages.Prepare,
	}
	reads := &service.PersonalReads{Store: store, Storages: personal, Readers: storages, Objects: objects, Kinds: personalKinds(storages, true), Drive: drive}
	jobs := &service.PluginJobs{Objects: objects}
	objects.Changed = jobs.Changed
	conversations.Objects = objects

	return httpserver.Options{
		Shares:            &service.Shares{Store: store, Conversations: store, Objects: objects, Workspaces: workspaces, Access: access},
		PluginObjects:     objects,
		PluginJobs:        jobs,
		Conversations:     conversations,
		MCP:               mcp,
		Extensions:        extensions,
		Previews:          previews,
		Renders:           renders,
		Workspaces:        workspaces,
		Onboarding:        onboarding,
		WorkspaceStore:    store,
		Storages:          storages,
		ReadLocations:     store,
		PersonalStorages:  personal,
		PersonalReads:     reads,
		ShellModules:      modules,
		Definitions:       &definitions.Syncer{Dir: conf.DefinitionsDir, Store: store, Modules: modules, Extensions: extensions},
		BaseURL:           conf.HTTP.BaseURL,
		Access:            access,
		LLM:               llm,
		Policies:          store,
		LLMStore:          store,
		Audit:             store,
		Tokens:            tokens,
		IdentityProviders: idps,
		Ping:              store.Ping,
	}
}
