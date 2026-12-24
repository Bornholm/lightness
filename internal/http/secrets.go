package http

import (
	"context"
	"net/http"
	"strings"

	"github.com/bornholm/lightness/internal/adapter/secret"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

// typedSecret is what an administrator gave for a secret: the secret itself,
// sealed here, or a reference. Keep says they gave neither, and did not ask to
// remove the one already there.
type typedSecret struct {
	Sealed []byte
	Ref    string
	Keep   bool
}

// typedSecret reads the fields view.SecretInput draws. A typed secret wins over
// a reference. The message says why the form is refused, and never quotes what
// was typed.
func (s *Server) typedSecret(r *http.Request, name, refName, label string) (typedSecret, string) {
	if typed := r.PostFormValue(name); typed != "" {
		sealed, err := s.seal(r.Context(), typed)
		if err != nil {
			return typedSecret{}, label + " : " + adminCause(err)
		}

		return typedSecret{Sealed: sealed}, ""
	}

	ref := strings.TrimSpace(r.PostFormValue(refName))
	if ref != "" && !secret.Valid(ref) {
		return typedSecret{}, label + " : la référence s'écrit env:NOM ou file:/chemin. Pour donner le secret lui-même, utilisez l'autre champ."
	}

	return typedSecret{Ref: ref, Keep: ref == "" && r.PostFormValue("clear_"+name) != "true"}, ""
}

// secretRef is typedSecret for a secret stored as a reference. Kept is the
// current one: it stays when it is sealed and the form gives nothing. A plain
// reference is in its field, which empties it.
func (s *Server) secretRef(r *http.Request, name, refName, label, kept string) (string, string) {
	given, message := s.typedSecret(r, name, refName, label)

	switch {
	case message != "":
		return "", message
	case len(given.Sealed) > 0:
		return secret.SealedRef(given.Sealed), ""
	case given.Keep && strings.HasPrefix(kept, port.SealedRefPrefix):
		return kept, ""
	default:
		return given.Ref, ""
	}
}

func (s *Server) seal(ctx context.Context, plain string) ([]byte, error) {
	if s.Storages.Sealer == nil {
		return nil, errors.WithStack(port.ErrNoEncryptionKey)
	}

	sealed, err := s.Storages.Sealer.Seal(ctx, plain)

	return sealed, errors.WithStack(err)
}

// canSeal tells whether the forms may offer to type a secret.
func (s *Server) canSeal(ctx context.Context) bool {
	return s.Storages.Sealer != nil && s.Storages.Sealer.Available(ctx) == nil
}

// sealCause says why a secret cannot be sealed or opened, or "" for any other
// error.
func sealCause(err error) string {
	switch {
	case errors.Is(err, port.ErrNoEncryptionKey):
		return "aucune clé de chiffrement n'est configurée sur l'instance."
	case errors.Is(err, port.ErrUnsealFailed):
		return "le secret enregistré ne peut plus être lu, la clé de chiffrement a changé. Saisissez-le de nouveau."
	default:
		return ""
	}
}

// adminCause says an error to an administrator. It may quote a host or a path,
// which they need. Connectors keep the credentials out of their errors.
func adminCause(err error) string {
	if cause := sealCause(err); cause != "" {
		return cause
	}

	return err.Error()
}
