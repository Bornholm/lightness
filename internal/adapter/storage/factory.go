package storage

import (
	"context"
	"net/http"
	"sort"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

// OpenFunc builds a connector from the configuration of a location. The
// factory opens the sealed secrets and resolves the references, whose key ends
// with "_ref", before the call. Both are passed under the key of the field.
//
// Client is nil for an administered location: the connector uses its own
// default client. For a personal location, it is the guarded client the
// connector must send every request with.
type OpenFunc func(config map[string]string, client *http.Client) (port.Connector, error)

// Field describes one setting of a connector kind, for the forms.
type Field struct {
	Key   string
	Label string
	// Secret fields are sealed. An administered location may hold a
	// reference instead, under Key + "_ref".
	Secret   bool
	Required bool
	// ReadLabel replaces Label for a read-only location.
	ReadLabel string
	// AdminOnly fields do not exist for a personal location.
	AdminOnly bool
}

// Kind is a connector an administrator can pick.
type Kind struct {
	Name   string
	Fields []Field
	Open   OpenFunc
	// OpenReader opens a read-only location. Nil, Open does: only a kind
	// whose Open creates something needs it.
	OpenReader func(config map[string]string) (port.Reader, error)
	// Personal tells whether users may create personal locations of this
	// kind. Only connectors that reach a remote service over HTTPS qualify:
	// a connector that reads the disk of the server never does.
	Personal bool
}

// PersonalFields returns the fields of the kind a personal location has.
func (k Kind) PersonalFields() []Field {
	fields := make([]Field, 0, len(k.Fields))
	for _, field := range k.Fields {
		if !field.AdminOnly {
			fields = append(fields, field)
		}
	}

	return fields
}

// AccountKind is a connector that uses the account a user linked. It serves
// their personal locations and no other: the instance has no account.
type AccountKind struct {
	Name string
	// Fields are those of a read-only location, and StorageFields those of a
	// location for workspaces. None is a secret.
	Fields, StorageFields []Field
	// OpenReader checks the configuration and reaches nothing.
	OpenReader func(config map[string]string, ownerID string) (port.Reader, error)
	// Open opens a location Prepare returned the configuration of. It
	// returns port.ErrAccountNotLinked without an account that may write. Nil,
	// with Prepare, for a kind that serves read-only locations alone.
	Open func(ctx context.Context, config map[string]string, ownerID string) (port.Connector, error)
	// Prepare checks a location for workspaces with the service, before it is
	// saved, and returns the configuration to keep.
	Prepare func(ctx context.Context, config map[string]string, ownerID string) (map[string]string, error)
}

// Factory opens connectors by kind. Additional connectors register here and
// pass the same conformance suite.
type Factory struct {
	Secrets port.SecretResolver
	// Sealer opens the secrets typed in a form. Nil, personal locations are
	// unavailable and administered ones only have references.
	Sealer port.SecretSealer
	// Network gives the client of personal locations. Nil, personal
	// locations are unavailable.
	Network interface{ Client() *http.Client }
	// Accounts are the connectors that need the account of a user.
	Accounts []AccountKind

	kinds map[string]Kind
}

// NewFactory returns a factory knowing the given kinds.
func NewFactory(secrets port.SecretResolver, kinds ...Kind) *Factory {
	f := &Factory{Secrets: secrets, kinds: map[string]Kind{}}
	for _, kind := range kinds {
		f.kinds[kind.Name] = kind
	}

	return f
}

// Kinds returns the known kinds, sorted by name.
func (f *Factory) Kinds() []Kind {
	kinds := make([]Kind, 0, len(f.kinds))
	for _, kind := range f.kinds {
		kinds = append(kinds, kind)
	}

	sort.Slice(kinds, func(i, j int) bool { return kinds[i].Name < kinds[j].Name })

	return kinds
}

// PersonalKinds returns the kinds a user may pick for a personal location,
// sorted by name.
func (f *Factory) PersonalKinds() []Kind {
	kinds := []Kind{}
	for _, kind := range f.Kinds() {
		if kind.Personal {
			kinds = append(kinds, kind)
		}
	}

	return kinds
}

// Kind returns a kind by name.
func (f *Factory) Kind(name string) (Kind, bool) {
	kind, ok := f.kinds[name]

	return kind, ok
}

// account returns the kind that needs the account of a user, or nil.
func (f *Factory) account(name string) *AccountKind {
	for i := range f.Accounts {
		if f.Accounts[i].Name == name {
			return &f.Accounts[i]
		}
	}

	return nil
}

// Prepare checks a personal location that uses the account of its owner, and
// completes its configuration. It does nothing to the others.
func (f *Factory) Prepare(ctx context.Context, location *model.StorageLocation) error {
	kind := f.account(location.Kind)
	if kind == nil || kind.Prepare == nil || !location.Personal() {
		return nil
	}

	config, err := kind.Prepare(ctx, location.Config, location.OwnerID)
	if err != nil {
		return errors.WithStack(err)
	}
	location.Config = config

	return nil
}

// Open implements port.ConnectorFactory.
func (f *Factory) Open(ctx context.Context, location *model.StorageLocation) (port.Connector, error) {
	if kind := f.account(location.Kind); kind != nil {
		if kind.Open == nil || !location.Personal() {
			return nil, errors.Errorf("storage connector %q does not serve this location", kind.Name)
		}

		connector, err := kind.Open(ctx, location.Config, location.OwnerID)
		if err != nil {
			return nil, errors.WithStack(err)
		}

		return connector, nil
	}

	kind, ok := f.kinds[location.Kind]
	if !ok {
		return nil, errors.Errorf("unknown storage connector %q", location.Kind)
	}

	if location.Personal() {
		return f.openPersonal(ctx, kind, location.Config, location.SealedSecrets)
	}

	resolved, err := f.resolve(ctx, kind, location.Config, location.SealedSecrets)
	if err != nil {
		return nil, err
	}

	connector, err := kind.Open(resolved, nil)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	return connector, nil
}

// readOnly hides the writing methods of a connector, even from a type
// assertion.
type readOnly struct{ port.Reader }

// Walk implements port.Walker. A connector that has no use for it, such as S3
// whose listing is flat, gives every file.
func (r readOnly) Walk(ctx context.Context, enter func(dir string) bool) ([]port.ObjectInfo, error) {
	if walker, ok := r.Reader.(port.Walker); ok {
		return walker.Walk(ctx, enter)
	}

	return r.Scan(ctx, "")
}

// OpenReader implements port.ReaderFactory.
func (f *Factory) OpenReader(ctx context.Context, location *model.ReadLocation) (port.Reader, error) {
	if kind := f.account(location.Kind); kind != nil {
		if !location.Personal() {
			return nil, errors.Errorf("storage connector %q needs the account of a user", kind.Name)
		}

		reader, err := kind.OpenReader(location.Config, location.OwnerID)
		if err != nil {
			return nil, errors.WithStack(err)
		}

		return readOnly{reader}, nil
	}

	kind, ok := f.kinds[location.Kind]
	if !ok {
		return nil, errors.Errorf("unknown storage connector %q", location.Kind)
	}

	if location.Personal() {
		connector, err := f.openPersonal(ctx, kind, location.Config, location.SealedSecrets)
		if err != nil {
			return nil, err
		}

		return readOnly{connector}, nil
	}

	resolved, err := f.resolve(ctx, kind, location.Config, location.SealedSecrets)
	if err != nil {
		return nil, err
	}

	if kind.OpenReader != nil {
		reader, err := kind.OpenReader(resolved)
		if err != nil {
			return nil, errors.WithStack(err)
		}

		return readOnly{reader}, nil
	}

	connector, err := kind.Open(resolved, nil)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	return readOnly{connector}, nil
}

// resolve reads the secrets of an administered location: the ones typed in the
// form, and the ones its configuration refers to.
func (f *Factory) resolve(ctx context.Context, kind Kind, config map[string]string, sealed map[string][]byte) (map[string]string, error) {
	resolved := make(map[string]string, len(config))
	for key, value := range config {
		resolved[key] = value
	}

	for _, field := range kind.Fields {
		if !field.Secret {
			continue
		}

		if len(sealed[field.Key]) > 0 {
			if f.Sealer == nil {
				return nil, errors.WithStack(port.ErrNoEncryptionKey)
			}

			value, err := f.Sealer.Open(ctx, sealed[field.Key])
			if err != nil {
				return nil, errors.WithStack(err)
			}

			resolved[field.Key] = value

			continue
		}

		ref := config[field.Key+"_ref"]
		if ref == "" {
			continue
		}

		value, err := f.Secrets.Resolve(ctx, ref)
		if err != nil {
			return nil, errors.WithStack(err)
		}

		resolved[field.Key] = value
	}

	return resolved, nil
}

// openPersonal builds the configuration of a personal location from its
// fields only: whatever else its row holds, a reference to a secret of the
// instance or a setting reserved to administrators, is ignored.
func (f *Factory) openPersonal(ctx context.Context, kind Kind, config map[string]string, sealed map[string][]byte) (port.Connector, error) {
	if !kind.Personal {
		return nil, errors.Errorf("storage connector %q is not available for a personal location", kind.Name)
	}

	if f.Sealer == nil || f.Network == nil {
		return nil, errors.WithStack(port.ErrNoEncryptionKey)
	}

	resolved := map[string]string{}

	for _, field := range kind.PersonalFields() {
		if !field.Secret {
			if value := config[field.Key]; value != "" {
				resolved[field.Key] = value
			}

			continue
		}

		value, err := f.Sealer.Open(ctx, sealed[field.Key])
		if err != nil {
			return nil, errors.WithStack(err)
		}

		if value != "" {
			resolved[field.Key] = value
		}
	}

	connector, err := kind.Open(resolved, f.Network.Client())
	if err != nil {
		return nil, errors.WithStack(err)
	}

	return connector, nil
}

var (
	_ port.ConnectorFactory = &Factory{}
	_ port.ReaderFactory    = &Factory{}
)
