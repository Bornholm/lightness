package local_test

import (
	"testing"

	"github.com/bornholm/lightness/internal/adapter/storage/local"
	"github.com/bornholm/lightness/internal/adapter/storage/storagetest"
)

func TestConformance(t *testing.T) {
	connector, err := local.New(t.TempDir())
	if err != nil {
		t.Fatalf("%+v", err)
	}

	storagetest.Run(t, connector)
}
