package backup_test

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/bornholm/lightness/internal/backup"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/service"
)

// The files deposited in a knowledge base go with the archive, in each
// version a document holds; those of a deleted base do not.
func TestExportRestore_KnowledgeDeposits(t *testing.T) {
	ctx := context.Background()
	src := newSource(t)

	locations, err := src.store.ListStorages(ctx)
	if err != nil || len(locations) != 1 {
		t.Fatalf("locations: %v, %v", locations, err)
	}

	now := time.Now().UTC().Truncate(time.Second)

	put := func(baseID, content string) {
		t.Helper()

		if err := src.connector.WriteProvisional(ctx, "kb/"+baseID+"/staging/x", strings.NewReader(content)); err != nil {
			t.Fatalf("%+v", err)
		}
		if err := src.connector.Commit(ctx, "kb/"+baseID+"/staging/x", "kb/"+baseID+"/objects/"+digest(content)); err != nil {
			t.Fatalf("%+v", err)
		}
	}

	base := &model.KnowledgeBase{Name: "Procédures", StorageID: locations[0].ID, CollectionID: "c1", Status: model.KnowledgeBaseActive, CreatedAt: now, UpdatedAt: now}
	if err := src.store.CreateKnowledgeBase(ctx, base, 0); err != nil {
		t.Fatalf("%+v", err)
	}

	upload, err := src.store.UploadSource(ctx, base.ID, now)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	indexed, pending := "# Guide\n\nv1\n", "# Guide\n\nv2\n"
	put(base.ID, indexed)
	put(base.ID, pending)

	document, err := src.store.PutKnowledgeDocument(ctx, &model.KnowledgeDocument{
		BaseID: base.ID, SourceID: upload.ID, Path: "guide.md", PendingSHA256: digest(indexed), PendingSize: int64(len(indexed)),
	}, 100, service.KnowledgeSourceURL, now)
	if err != nil {
		t.Fatalf("%+v", err)
	}
	if _, err := src.store.SettleKnowledgeDocument(ctx, base.ID, document.ID, digest(indexed), "", func(sha string) string { return sha }, now); err != nil {
		t.Fatalf("%+v", err)
	}
	if _, err := src.store.PutKnowledgeDocument(ctx, &model.KnowledgeDocument{
		BaseID: base.ID, SourceID: upload.ID, Path: "guide.md", PendingSHA256: digest(pending), PendingSize: int64(len(pending)),
	}, 100, service.KnowledgeSourceURL, now); err != nil {
		t.Fatalf("%+v", err)
	}

	archive := src.export()

	deposits := entries(t, archive, "knowledge/")
	if len(deposits) != 2 || deposits["knowledge/"+base.ID+"/"+digest(indexed)] != indexed || deposits["knowledge/"+base.ID+"/"+digest(pending)] != pending {
		t.Fatalf("deposits in the archive: %v", deposits)
	}

	dst := newInstance(t)
	if err := backup.Restore(ctx, dst.store, dst.factory, bytes.NewReader(archive), backup.RestoreOptions{}); err != nil {
		t.Fatalf("%+v", err)
	}

	for _, content := range []string{indexed, pending} {
		if got := readObject(t, dst.connector, "kb/"+base.ID+"/objects/"+digest(content)); string(got) != content {
			t.Fatalf("restored %q", got)
		}
	}

	// A deposit missing from the archive fails the restore.
	cut := rewrite(t, archive, func(name string, content []byte) ([]byte, bool) {
		return content, name != "knowledge/"+base.ID+"/"+digest(pending)
	})
	if err := backup.Restore(ctx, newInstance(t).store, newInstance(t).factory, bytes.NewReader(cut), backup.RestoreOptions{}); err == nil || !strings.Contains(err.Error(), "guide.md") {
		t.Fatalf("a restore without a deposit: %v", err)
	}
}
