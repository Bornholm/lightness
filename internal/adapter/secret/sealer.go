package secret

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/hex"

	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

// Sealer encrypts secrets with AES-GCM under the instance key, a 32-byte
// key written in hexadecimal and given by a secret reference. The key is
// read on each use, so a changed file applies without a restart. A sealed
// value is the random nonce followed by the ciphertext.
type Sealer struct {
	Secrets port.SecretResolver
	// KeyRef is a secret reference to the key. Empty, nothing can be
	// sealed.
	KeyRef string
}

func (s *Sealer) key(ctx context.Context) ([]byte, error) {
	if s.KeyRef == "" {
		return nil, errors.WithStack(port.ErrNoEncryptionKey)
	}

	value, err := s.Secrets.Resolve(ctx, s.KeyRef)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	key, err := hex.DecodeString(value)
	if err != nil || len(key) != 32 {
		return nil, errors.New("the token encryption key must be 32 bytes, hex encoded")
	}

	return key, nil
}

func (s *Sealer) gcm(ctx context.Context) (cipher.AEAD, error) {
	key, err := s.key(ctx)
	if err != nil {
		return nil, err
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	aead, err := cipher.NewGCM(block)

	return aead, errors.WithStack(err)
}

// Available implements port.SecretSealer.
func (s *Sealer) Available(ctx context.Context) error {
	_, err := s.key(ctx)

	return err
}

// Seal implements port.SecretSealer. An empty value stays empty.
func (s *Sealer) Seal(ctx context.Context, plain string) ([]byte, error) {
	if plain == "" {
		return nil, nil
	}

	aead, err := s.gcm(ctx)
	if err != nil {
		return nil, err
	}

	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, errors.WithStack(err)
	}

	return aead.Seal(nonce, nonce, []byte(plain), nil), nil
}

// Open implements port.SecretSealer.
func (s *Sealer) Open(ctx context.Context, sealed []byte) (string, error) {
	if len(sealed) == 0 {
		return "", nil
	}

	aead, err := s.gcm(ctx)
	if err != nil {
		return "", err
	}

	if len(sealed) < aead.NonceSize() {
		return "", errors.WithStack(port.ErrUnsealFailed)
	}

	plain, err := aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], nil)
	if err != nil {
		// The cause of the cipher says nothing more.
		return "", errors.WithStack(port.ErrUnsealFailed)
	}

	return string(plain), nil
}

var _ port.SecretSealer = &Sealer{}
