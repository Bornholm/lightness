package port

import "context"

// BackupStore is the logical view of the database a backup needs. It stays
// independent of the SQL dialect and of the persistence library: a table is
// a name, and a row is a pointer to one of the core model types (for
// example *model.Workspace), which encodes to JSON and decodes back without
// loss. The backup package only ever sees those values.
type BackupStore interface {
	// SchemaVersion identifies the shape of the rows. A dump is only
	// loaded by a store with the same version.
	SchemaVersion() int
	// BackupTables lists the tables a backup carries, in an order where
	// loading them one after the other satisfies every reference.
	BackupTables() []string
	// DumpTable reads a table by batches of at most batchSize rows, in
	// primary key order, and calls fn with each batch. It never holds the
	// whole table in memory. fn must not call the store.
	DumpTable(ctx context.Context, table string, batchSize int, fn func(rows []any) error) error
	// LoadTables runs fn in one transaction: either every row fn inserts
	// is kept, or none when fn or the commit fails. Unless wipe is set, it
	// returns ErrConflict when any table of the store already holds a row.
	// With wipe, every table of the store, including those a backup does
	// not carry, is emptied first. fn must not call the store outside of
	// the loader it receives.
	LoadTables(ctx context.Context, wipe bool, fn func(loader TableLoader) error) error
}

// TableLoader inserts rows inside the transaction of LoadTables.
type TableLoader interface {
	// NewRow returns a pointer to a zero row of a table, ready to be
	// decoded into. It returns ErrInvalid for a table the store does not
	// know.
	NewRow(table string) (any, error)
	// Insert adds rows built by NewRow to a table.
	Insert(table string, rows []any) error
}
