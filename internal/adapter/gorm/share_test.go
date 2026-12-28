package gorm

import (
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

func TestShares_BoundsAndExpiry(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	now := time.Now()

	made := 0
	create := func(owner string, size int, at time.Time) error {
		made++
		id := strconv.Itoa(made)

		return store.CreateShare(ctx, &model.Share{
			ID: id, Token: "token-" + id, OwnerID: owner, WorkspaceID: "w", Kind: model.ShareFile, Size: int64(size),
			CreatedAt: at, ExpiresAt: at.Add(time.Hour),
		}, make([]byte, size), 2, 100)
	}

	if err := create("alice", 60, now); err != nil {
		t.Fatal(err)
	}
	if err := create("alice", 60, now); !errors.Is(err, port.ErrConflict) {
		t.Fatalf("the copies of one person have a size limit, got %v", err)
	}
	if err := create("alice", 1, now); err != nil {
		t.Fatal(err)
	}
	if err := create("alice", 1, now); !errors.Is(err, port.ErrConflict) {
		t.Fatalf("and a count limit, got %v", err)
	}
	if err := create("bob", 60, now); err != nil {
		t.Fatalf("each person has their own: %v", err)
	}

	// The next share, once those are expired, takes them and their copies out.
	later := now.Add(2 * time.Hour)
	if _, err := store.ShareByToken(ctx, "token-1", later); !errors.Is(err, port.ErrNotFound) {
		t.Fatalf("an expired share opened: %v", err)
	}
	if err := create("alice", 60, later); err != nil {
		t.Fatal(err)
	}
	var shares, contents int64
	store.db.Model(&model.Share{}).Count(&shares)
	store.db.Model(&model.ShareContent{}).Count(&contents)
	if shares != 1 || contents != 1 {
		t.Fatalf("%d shares and %d copies are left", shares, contents)
	}

	// A restore must not open again a link revoked since the backup.
	for _, table := range []string{"shares", "share_contents"} {
		if slices.Contains(store.BackupTables(), table) {
			t.Errorf("the backup holds %s", table)
		}
	}
}
