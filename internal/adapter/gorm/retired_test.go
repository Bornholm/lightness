package gorm

import (
	"testing"

	"github.com/bornholm/lightness/internal/core/port"
)

// The tables of the knowledge bases stay in a database upgraded from 0.19.
// A forced restore empties them with the others, and a store without them
// restores as well.
func TestLoadTables_WipesRetiredTables(t *testing.T) {
	store := newTestStore(t)
	ctx := t.Context()

	if err := store.LoadTables(ctx, true, func(port.TableLoader) error { return nil }); err != nil {
		t.Fatalf("a store without the retired tables: %+v", err)
	}

	for _, statement := range []string{
		"CREATE TABLE knowledge_bases (id TEXT PRIMARY KEY)",
		"CREATE TABLE knowledge_documents (id TEXT PRIMARY KEY, base_id TEXT)",
		"INSERT INTO knowledge_bases (id) VALUES ('kb-1')",
		"INSERT INTO knowledge_documents (id, base_id) VALUES ('doc-1', 'kb-1')",
	} {
		if err := store.db.Exec(statement).Error; err != nil {
			t.Fatalf("%s: %+v", statement, err)
		}
	}

	if err := store.LoadTables(ctx, true, func(port.TableLoader) error { return nil }); err != nil {
		t.Fatalf("%+v", err)
	}

	for _, table := range []string{"knowledge_bases", "knowledge_documents"} {
		var count int64
		if err := store.db.Table(table).Count(&count).Error; err != nil {
			t.Fatalf("%+v", err)
		}

		if count != 0 {
			t.Errorf("%s keeps %d rows after a forced restore", table, count)
		}
	}
}
