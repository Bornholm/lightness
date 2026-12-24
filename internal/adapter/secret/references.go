package secret

import (
	"context"
	"encoding/base64"
	"strings"

	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

// References resolves the references of the catalogs, the sealed ones too. The
// configuration has no use for a sealed reference: it goes through Resolver
// alone, as the key that opens them does.
type References struct {
	Resolver port.SecretResolver
	Sealer   port.SecretSealer
}

// Resolve implements port.SecretResolver.
func (r *References) Resolve(ctx context.Context, ref string) (string, error) {
	encoded, ok := strings.CutPrefix(ref, port.SealedRefPrefix)
	if !ok {
		value, err := r.Resolver.Resolve(ctx, ref)

		return value, errors.WithStack(err)
	}

	sealed, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(sealed) == 0 {
		return "", errors.WithStack(port.ErrUnsealFailed)
	}

	if r.Sealer == nil {
		return "", errors.WithStack(port.ErrNoEncryptionKey)
	}

	value, err := r.Sealer.Open(ctx, sealed)

	return value, errors.WithStack(err)
}

// SealedRef writes a sealed value as a reference.
func SealedRef(sealed []byte) string {
	return port.SealedRefPrefix + base64.StdEncoding.EncodeToString(sealed)
}

var _ port.SecretResolver = &References{}
