package storage_test

import (
	"context"
	"testing"

	"github.com/bornholm/lightness/internal/adapter/secret"
	"github.com/bornholm/lightness/internal/adapter/storage"
	"github.com/bornholm/lightness/internal/adapter/storage/local"
	"github.com/bornholm/lightness/internal/adapter/storage/webdav"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
)

func TestOpenReaderHasNoWayToWrite(t *testing.T) {
	factory := storage.NewFactory(secret.Resolver{}, local.Definition(), webdav.Definition())

	for kind, config := range map[string]map[string]string{"local-server": {"root": t.TempDir()}, "webdav": {"url": "https://exemple.fr/"}} {
		reader, err := factory.OpenReader(context.Background(), &model.ReadLocation{Kind: kind, Config: config})
		if err != nil {
			t.Fatalf("%s: %+v", kind, err)
		}
		if _, ok := reader.(port.Connector); ok {
			t.Errorf("%s: the reader is a connector", kind)
		}
	}

	if reader, err := factory.OpenReader(context.Background(), &model.ReadLocation{Kind: "local-server"}); err == nil || reader != nil {
		t.Errorf("a location without root gave %v, %v", reader, err)
	}
}
