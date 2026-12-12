// Package secret resolves secret references. The catalog and the
// configuration only ever hold references, so a database dump or an
// administration page cannot leak a key.
package secret

import (
	"context"
	"os"
	"strings"

	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

// Resolver reads "env:NAME" from the environment and "file:/path" from a
// file, trimming the trailing newline an editor leaves.
type Resolver struct{}

func (Resolver) Resolve(_ context.Context, ref string) (string, error) {
	scheme, rest, ok := strings.Cut(ref, ":")
	if !ok || rest == "" {
		return "", errors.Errorf("invalid secret reference: expected env:NAME or file:/path")
	}

	switch scheme {
	case "env":
		value, found := os.LookupEnv(rest)
		if !found {
			return "", errors.Errorf("secret reference env:%s designates an unset variable", rest)
		}

		return value, nil
	case "file":
		data, err := os.ReadFile(rest)
		if err != nil {
			// The path is configuration, not a secret, but the error of
			// the operating system adds nothing an administrator needs.
			return "", errors.Errorf("secret reference file:%s cannot be read", rest)
		}

		return strings.TrimRight(string(data), "\r\n"), nil
	default:
		return "", errors.Errorf("unknown secret reference scheme %q", scheme)
	}
}

// Valid reports whether ref has a known scheme, without reading it.
func Valid(ref string) bool {
	scheme, rest, ok := strings.Cut(ref, ":")

	return ok && rest != "" && (scheme == "env" || scheme == "file")
}

var _ port.SecretResolver = Resolver{}
