package storage

import (
	"context"
	"sort"

	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

// OpenFunc builds a connector from the configuration of a location. Values
// whose key ends with "_ref" are secret references, resolved by the factory
// before the call and passed under the key without the suffix.
type OpenFunc func(config map[string]string) (port.Connector, error)

// Field describes one setting of a connector kind, for the administration
// form.
type Field struct {
	Key   string
	Label string
	// Secret fields are stored as references, under Key + "_ref".
	Secret   bool
	Required bool
}

// Kind is a connector an administrator can pick.
type Kind struct {
	Name   string
	Fields []Field
	Open   OpenFunc
}

// Factory opens connectors by kind. Additional connectors register here and
// pass the same conformance suite.
type Factory struct {
	Secrets port.SecretResolver
	kinds   map[string]Kind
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

// Kind returns a kind by name.
func (f *Factory) Kind(name string) (Kind, bool) {
	kind, ok := f.kinds[name]

	return kind, ok
}

func (f *Factory) Open(ctx context.Context, kindName string, config map[string]string) (port.Connector, error) {
	kind, ok := f.kinds[kindName]
	if !ok {
		return nil, errors.Errorf("unknown storage connector %q", kindName)
	}

	resolved := make(map[string]string, len(config))
	for key, value := range config {
		resolved[key] = value
	}

	for _, field := range kind.Fields {
		if !field.Secret {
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

	connector, err := kind.Open(resolved)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	return connector, nil
}

var _ port.ConnectorFactory = &Factory{}
