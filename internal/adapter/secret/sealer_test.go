package secret_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/bornholm/lightness/internal/adapter/secret"
	"github.com/bornholm/lightness/internal/core/port"
)

func TestSealer(t *testing.T) {
	ctx := context.Background()
	t.Setenv("SEALER_TEST_KEY", strings.Repeat("ab", 32))
	t.Setenv("SEALER_OTHER_KEY", strings.Repeat("cd", 32))

	sealer := &secret.Sealer{Secrets: secret.Resolver{}, KeyRef: "env:SEALER_TEST_KEY"}

	sealed, err := sealer.Seal(ctx, "mot-de-passe-webdav")
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if bytes.Contains(sealed, []byte("mot-de-passe-webdav")) {
		t.Fatalf("the sealed value holds the secret")
	}

	again, err := sealer.Seal(ctx, "mot-de-passe-webdav")
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if bytes.Equal(sealed, again) {
		t.Errorf("two seals of the same secret are equal: the nonce is not random")
	}

	plain, err := sealer.Open(ctx, sealed)
	if err != nil || plain != "mot-de-passe-webdav" {
		t.Fatalf("want the secret back, got %q, %v", plain, err)
	}

	other := &secret.Sealer{Secrets: secret.Resolver{}, KeyRef: "env:SEALER_OTHER_KEY"}
	if _, err := other.Open(ctx, sealed); !errors.Is(err, port.ErrUnsealFailed) {
		t.Errorf("another key: want ErrUnsealFailed, got %v", err)
	}

	if _, err := sealer.Open(ctx, sealed[:4]); !errors.Is(err, port.ErrUnsealFailed) {
		t.Errorf("truncated value: want ErrUnsealFailed, got %v", err)
	}

	none := &secret.Sealer{Secrets: secret.Resolver{}}
	if err := none.Available(ctx); !errors.Is(err, port.ErrNoEncryptionKey) {
		t.Errorf("no key: want ErrNoEncryptionKey, got %v", err)
	}

	if _, err := none.Seal(ctx, "x"); !errors.Is(err, port.ErrNoEncryptionKey) {
		t.Errorf("no key: want ErrNoEncryptionKey, got %v", err)
	}
}
