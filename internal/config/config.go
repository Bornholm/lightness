// Package config reads the configuration from the environment.
package config

import (
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/caarlos0/env/v11"
	"github.com/pkg/errors"
)

// Prefix starts every environment variable lightness reads.
const Prefix = "LIGHTNESS_"

type Config struct {
	Logger  Logger  `envPrefix:"LOGGER_"`
	HTTP    HTTP    `envPrefix:"HTTP_"`
	Storage Storage `envPrefix:"STORAGE_"`
	Session Session `envPrefix:"SESSION_"`
	Plugins Plugins `envPrefix:"PLUGINS_"`

	// DefinitionsDir is the directory that holds the workspace templates,
	// the skills and the modules of the shell, as files. Empty, the
	// instance keeps what its database holds and nothing can be added.
	DefinitionsDir string `env:"DEFINITIONS_DIR"`

	UserStorage UserStorage `envPrefix:"USER_STORAGE_"`
	MCP         MCP         `envPrefix:"MCP_"`
	Render      Render      `envPrefix:"RENDER_"`
	Knowledge   Knowledge   `envPrefix:"KNOWLEDGE_"`

	// DefaultExtensions installs and approves the Web extensions the
	// binary ships with (PDF viewer, HTML preview, memory) at start.
	DefaultExtensions bool `env:"DEFAULT_EXTENSIONS" envDefault:"true"`

	// BootstrapAdmins lists verified emails that get the admin role even
	// when no affiliation rule matches. It is how the first administrator
	// gets in, and how access is recovered after a bad rule set.
	BootstrapAdmins []string `env:"BOOTSTRAP_ADMINS" envSeparator:","`

	// TokenEncryptionKeyRef is a secret reference to the 32-byte key, hex
	// encoded, that encrypts the LLM tokens users hold.
	TokenEncryptionKeyRef string `env:"TOKEN_ENCRYPTION_KEY_REF"`

	// IdentityProviders is filled from LIGHTNESS_IDPS and the
	// LIGHTNESS_IDP_<NAME>_* variables.
	IdentityProviders []IdentityProvider `env:"-"`
}

type Logger struct {
	Level  string `env:"LEVEL" envDefault:"info"`
	Format string `env:"FORMAT" envDefault:"text"`
}

type HTTP struct {
	Address string `env:"ADDRESS" envDefault:":3000"`
	// BaseURL is the public URL of the instance. OAuth2 redirect URLs are
	// built from it, never from the request.
	BaseURL string `env:"BASE_URL" envDefault:"http://localhost:3000"`
}

type Storage struct {
	// DatabaseDSN is a SQLite file path, or a postgres:// URL.
	DatabaseDSN string `env:"DATABASE_DSN" envDefault:"data/lightness.sqlite"`
}

type Session struct {
	TTL time.Duration `env:"TTL" envDefault:"12h"`
}

type Plugins struct {
	// Dir holds one manifest per plugin the operator deployed.
	Dir string `env:"DIR"`
	// InsecureDev starts plugins even when the isolation controls cannot
	// be applied. Never set it in production.
	InsecureDev bool `env:"INSECURE_DEV" envDefault:"false"`
}

// UserStorage configures the personal storage locations of users.
type UserStorage struct {
	// AllowedHosts lists the host names or addresses a personal location
	// may reach even when they resolve to an internal address. Empty, a
	// personal location reaches the public Internet only.
	AllowedHosts []string `env:"ALLOWED_HOSTS" envSeparator:","`
}

// MCP configures the outgoing connections to the remote MCP servers.
type MCP struct {
	// AllowedHosts lists the host names or addresses an MCP server may
	// have even when they resolve to an internal address. Only these may
	// be reached over plain HTTP.
	AllowedHosts []string `env:"ALLOWED_HOSTS" envSeparator:","`
}

// Render configures the service that takes screenshots of pages and prints
// them to PDF, a Gotenberg. Without URL, extensions cannot render.
type Render struct {
	// URL is the address of Gotenberg.
	URL string `env:"URL"`
	// CallbackURL is the address where Gotenberg reaches lightness, on the
	// network they share. It defaults to HTTP_BASE_URL.
	CallbackURL string `env:"CALLBACK_URL"`
	// Timeout bounds one rendering.
	Timeout time.Duration `env:"TIMEOUT" envDefault:"60s"`
}

// Knowledge configures the knowledge bases.
type Knowledge struct {
	// Dir holds the index of the knowledge bases. It is derived data, which
	// `lightness knowledge rebuild` recreates. Empty, the knowledge bases
	// are unavailable.
	Dir string `env:"DIR" envDefault:"data/knowledge"`
	// Workers is the number of documents indexed at the same time.
	Workers int `env:"WORKERS" envDefault:"1"`
	// TaskTimeout bounds the indexing of one document.
	TaskTimeout time.Duration `env:"TASK_TIMEOUT" envDefault:"10m"`
}

// IdentityProvider configures one way of signing in.
type IdentityProvider struct {
	Name string `env:"-"`
	// Type is "oidc" (Gitea, GitLab, Google, Keycloak...) or "github".
	Type string `env:"TYPE" envDefault:"oidc"`
	// Label is shown on the sign-in button. Defaults to the name.
	Label string `env:"LABEL"`
	// Issuer is the OIDC issuer URL. Unused by the github type.
	Issuer          string   `env:"ISSUER"`
	ClientID        string   `env:"CLIENT_ID"`
	ClientSecretRef string   `env:"CLIENT_SECRET_REF"`
	Scopes          []string `env:"SCOPES" envSeparator:","`
}

// Parse reads and validates the configuration.
func Parse() (*Config, error) {
	conf, err := env.ParseAsWithOptions[Config](env.Options{Prefix: Prefix})
	if err != nil {
		return nil, errors.WithStack(err)
	}

	for _, name := range splitList(os.Getenv(Prefix + "IDPS")) {
		idp, err := env.ParseAsWithOptions[IdentityProvider](env.Options{
			Prefix: Prefix + "IDP_" + envName(name) + "_",
		})
		if err != nil {
			return nil, errors.WithStack(err)
		}

		idp.Name = strings.ToLower(name)
		if idp.Label == "" {
			idp.Label = name
		}

		conf.IdentityProviders = append(conf.IdentityProviders, idp)
	}

	if err := conf.Validate(); err != nil {
		return nil, errors.WithStack(err)
	}

	return &conf, nil
}

// Validate refuses a configuration the server cannot run with.
func (c *Config) Validate() error {
	base, err := url.Parse(c.HTTP.BaseURL)
	if err != nil || base.Scheme == "" || base.Host == "" {
		return errors.Errorf("%sHTTP_BASE_URL must be an absolute URL, got %q", Prefix, c.HTTP.BaseURL)
	}

	c.HTTP.BaseURL = strings.TrimRight(c.HTTP.BaseURL, "/")

	seen := map[string]bool{}
	for _, idp := range c.IdentityProviders {
		if seen[idp.Name] {
			return errors.Errorf("identity provider %q is declared twice", idp.Name)
		}
		seen[idp.Name] = true

		if idp.ClientID == "" {
			return errors.Errorf("identity provider %q has no client id", idp.Name)
		}

		switch idp.Type {
		case "oidc":
			if idp.Issuer == "" {
				return errors.Errorf("identity provider %q has no issuer", idp.Name)
			}
		case "github":
		default:
			return errors.Errorf("identity provider %q has an unknown type %q", idp.Name, idp.Type)
		}
	}

	if c.Knowledge.Workers < 1 {
		return errors.Errorf("%sKNOWLEDGE_WORKERS must be at least 1, got %d", Prefix, c.Knowledge.Workers)
	}

	if c.Knowledge.TaskTimeout <= 0 {
		return errors.Errorf("%sKNOWLEDGE_TASK_TIMEOUT must be positive, got %s", Prefix, c.Knowledge.TaskTimeout)
	}

	for i, email := range c.BootstrapAdmins {
		c.BootstrapAdmins[i] = strings.ToLower(strings.TrimSpace(email))
	}

	return nil
}

func splitList(value string) []string {
	var items []string
	for _, item := range strings.Split(value, ",") {
		if item = strings.TrimSpace(item); item != "" {
			items = append(items, item)
		}
	}

	return items
}

// envName turns an identity provider name into its variable segment:
// "my-forge" reads LIGHTNESS_IDP_MY_FORGE_*.
func envName(name string) string {
	return strings.ToUpper(strings.NewReplacer("-", "_", ".", "_").Replace(name))
}
