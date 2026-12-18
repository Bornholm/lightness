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
	"github.com/bornholm/lightness/internal/adapter/knowledge"
	llmadapter "github.com/bornholm/lightness/internal/adapter/llm"
	"github.com/bornholm/lightness/internal/adapter/netguard"
	"github.com/bornholm/lightness/internal/adapter/oauthflow"
	pluginadapter "github.com/bornholm/lightness/internal/adapter/plugin"
	"github.com/bornholm/lightness/internal/adapter/secret"
	"github.com/bornholm/lightness/internal/adapter/storage"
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
	// Knowledge is nil when the knowledge bases are unavailable.
	Knowledge *knowledge.Engine

	stopKnowledge func()
	// waitFolders waits for the writes to the folders under way.
	waitFolders func()
}

// foldersGrace bounds the wait for the writes to the folders at shutdown:
// what is left catches up at the next start.
const foldersGrace = 30 * time.Second

// Close releases what the application holds.
func (a *App) Close() error {
	if a.stopKnowledge != nil {
		a.stopKnowledge()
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

	if a.Knowledge != nil {
		_ = a.Knowledge.Close()
	}

	if a.Plugins != nil {
		_ = a.Plugins.Close()
	}

	return errors.WithStack(a.Store.Close())
}

// Knowledge opens the index of the knowledge bases. An index that does not
// open leaves the bases unavailable without keeping the instance down.
func Knowledge(ctx context.Context, conf config.Knowledge) *knowledge.Engine {
	if conf.Dir == "" {
		slog.InfoContext(ctx, "knowledge bases are disabled: LIGHTNESS_KNOWLEDGE_DIR is empty")

		return nil
	}

	engine, err := knowledge.Open(ctx, knowledge.Config{Dir: conf.Dir})
	if err != nil {
		slog.ErrorContext(ctx, "the index of the knowledge bases does not open: they are unavailable",
			slog.String("dir", conf.Dir), slog.Any("error", err))

		return nil
	}

	return engine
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
		opts.Conversations.Remote = &pluginadapter.Remote{Supervisor: plugins}
	}

	app := &App{Store: store, Plugins: plugins, waitFolders: opts.Workspaces.StopFolders}

	// A write to the folder of a workspace that a restart cut short, or
	// that met an unreachable location, catches up.
	if err := opts.Workspaces.ResumeFolders(ctx); err != nil {
		slog.ErrorContext(ctx, "the folders of the workspaces were not caught up", slog.Any("error", err))
	}

	if engine := Knowledge(ctx, conf.Knowledge); engine != nil {
		app.Knowledge = engine
		opts.Knowledge.Engine = engine

		workers, cancel := context.WithCancel(ctx)
		done := make(chan struct{})

		go func() {
			defer close(done)

			if err := opts.Knowledge.Run(workers); err != nil {
				slog.ErrorContext(ctx, "the indexing of the knowledge bases stopped", slog.Any("error", err))
			}
		}()

		app.stopKnowledge = func() {
			cancel()
			<-done
		}
	}

	server, err := httpserver.New(opts)
	if err != nil {
		_ = app.Close()

		return nil, errors.WithStack(err)
	}

	app.Server = server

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
	kinds := []service.StorageKind{}

	for _, kind := range factory.PersonalKinds() {
		fields := []service.StorageField{}
		for _, field := range kind.PersonalFields() {
			fields = append(fields, service.StorageField{Key: field.Key, Label: field.Label, Secret: field.Secret, Required: field.Required})
		}

		kinds = append(kinds, service.StorageKind{Name: kind.Name, Fields: fields})
	}

	return kinds
}

// MCP builds the catalog of the remote MCP servers. Their requests, and
// those to the token endpoints of the oauth_user mode, go through a network
// guard: the addresses inside the network of the server are refused, except
// the hosts of LIGHTNESS_MCP_ALLOWED_HOSTS, which alone may be reached over
// plain HTTP. The credentials users give are sealed with the token
// encryption key.
func MCP(conf *config.Config, store *gormstore.Store, secrets port.SecretResolver) *service.MCP {
	guard := &netguard.Guard{AllowedHosts: conf.MCP.AllowedHosts, PlainHTTP: true}

	return &service.MCP{
		Store:        store,
		Client:       &mcpclient.Client{HTTP: guard.Client()},
		Secrets:      secrets,
		Sealer:       &secret.Sealer{Secrets: secrets, KeyRef: conf.TokenEncryptionKeyRef},
		OAuth:        &oauthflow.Client{Flow: oauthflow.Flow{HTTP: guard.Client()}, Secrets: secrets},
		AllowedHosts: conf.MCP.AllowedHosts,
	}
}

// Maintenance opens what the maintenance commands (backup, restore, verify)
// need, without the identity providers and the HTTP server they do not
// use. The caller closes the store.
func Maintenance(conf *config.Config) (*gormstore.Store, *storage.Factory, error) {
	store, err := gormstore.Open(conf.Storage.DatabaseDSN)
	if err != nil {
		return nil, nil, errors.WithStack(err)
	}

	return store, Storages(conf, secret.Resolver{}), nil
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

	tokens := &llmadapter.UserTokens{Store: store, Secrets: secrets, KeyRef: conf.TokenEncryptionKeyRef}

	llm := &service.LLM{Store: store, Secrets: secrets, Tokens: tokens, Clients: llmadapter.Factory{}, Discovery: llmadapter.Discovery{}}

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

	workspaces.OnDelete = store.DeleteConversation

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
		if sandbox.CommandTaken(name) {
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

	personal := &service.PersonalStorages{
		Store:      store,
		Connectors: storages,
		Sealer:     storages.Sealer,
		Kinds:      PersonalKinds(storages),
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

	// The engine joins in New: tests build their options without one.
	knowledgeBases := &service.Knowledge{
		Store: store, Locations: store, Connectors: storages,
		Workspaces: workspaces, Principals: access.PrincipalFor, Audit: store,
		Workers: conf.Knowledge.Workers, TaskTimeout: conf.Knowledge.TaskTimeout,
	}

	// A base that follows a workspace reads it again after a publication.
	workspaces.OnPublish = knowledgeBases.WorkspacePublished

	// The agent searches the bases its workspace attaches.
	conversations.ServerTools = append(conversations.ServerTools,
		service.KnowledgeSearchTool{Knowledge: knowledgeBases}, service.KnowledgeReadTool{Knowledge: knowledgeBases})

	return httpserver.Options{
		Knowledge:         knowledgeBases,
		Conversations:     conversations,
		MCP:               mcp,
		Extensions:        extensions,
		Previews:          previews,
		Renders:           renders,
		Workspaces:        workspaces,
		WorkspaceStore:    store,
		Storages:          storages,
		PersonalStorages:  personal,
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
