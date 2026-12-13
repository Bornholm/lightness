package testkit

import (
	"context"
	"errors"
	"io"
	"sync"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
)

// ErrInjected is the failure a Faulty connector returns.
var ErrInjected = errors.New("injected storage failure")

// Faulty wraps a connector and fails the operations a test designates.
type Faulty struct {
	port.Connector

	mu sync.Mutex
	// Fail is called before each operation with its name and key. A true
	// answer makes the operation fail without reaching the connector.
	Fail func(op, key string) bool
}

func (f *Faulty) fails(op, key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.Fail != nil && f.Fail(op, key)
}

// SetFail replaces the failure rule.
func (f *Faulty) SetFail(fail func(op, key string) bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.Fail = fail
}

func (f *Faulty) Read(ctx context.Context, key string) (io.ReadCloser, error) {
	if f.fails("read", key) {
		return nil, ErrInjected
	}

	return f.Connector.Read(ctx, key)
}

func (f *Faulty) Stat(ctx context.Context, key string) (int64, error) {
	if f.fails("stat", key) {
		return 0, ErrInjected
	}

	return f.Connector.Stat(ctx, key)
}

func (f *Faulty) WriteProvisional(ctx context.Context, key string, content io.Reader) error {
	if f.fails("write", key) {
		return ErrInjected
	}

	return f.Connector.WriteProvisional(ctx, key, content)
}

func (f *Faulty) Commit(ctx context.Context, provisionalKey, key string) error {
	if f.fails("commit", key) {
		return ErrInjected
	}

	return f.Connector.Commit(ctx, provisionalKey, key)
}

func (f *Faulty) Delete(ctx context.Context, key string) error {
	if f.fails("delete", key) {
		return ErrInjected
	}

	return f.Connector.Delete(ctx, key)
}

func (f *Faulty) DeletePrefix(ctx context.Context, prefix string) error {
	if f.fails("delete_prefix", prefix) {
		return ErrInjected
	}

	return f.Connector.DeletePrefix(ctx, prefix)
}

// StaticFactory opens the same connector whatever is asked.
type StaticFactory struct {
	Connector port.Connector
}

func (s StaticFactory) Open(context.Context, *model.StorageLocation) (port.Connector, error) {
	return s.Connector, nil
}
