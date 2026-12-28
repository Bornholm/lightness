package gorm

import (
	"context"
	"fmt"
	"reflect"
	"strings"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// schemaVersion identifies the shape of the persisted rows for backups. Bump
// it when a table is added or a model changes in a way an older dump cannot be
// loaded into, so a restore refuses the dump, which must hold every table,
// instead of losing columns silently.
const schemaVersion = 10

// retiredTables are the tables of the knowledge bases, removed in 0.20. The
// upgrade leaves them in the database, children first.
var retiredTables = []string{"knowledge_tasks", "knowledge_documents", "knowledge_sources", "knowledge_bases"}

// SchemaVersion implements port.BackupStore.
func (s *Store) SchemaVersion() int {
	return schemaVersion
}

// table describes one persisted model for the backup.
type table struct {
	name string
	typ  reflect.Type
	pk   []*schema.Field
}

func (s *Store) tables() ([]table, error) {
	tables := make([]table, 0, len(models))

	for _, m := range models {
		stmt := &gorm.Statement{DB: s.db}
		if err := stmt.Parse(m); err != nil {
			return nil, errors.WithStack(err)
		}

		if len(stmt.Schema.PrimaryFields) == 0 {
			return nil, errors.Errorf("table %q has no primary key", stmt.Schema.Table)
		}

		tables = append(tables, table{
			name: stmt.Schema.Table,
			typ:  reflect.TypeOf(m).Elem(),
			pk:   stmt.Schema.PrimaryFields,
		})
	}

	return tables, nil
}

func (s *Store) table(name string) (*table, error) {
	tables, err := s.tables()
	if err != nil {
		return nil, err
	}

	for i := range tables {
		if tables[i].name == name {
			return &tables[i], nil
		}
	}

	return nil, errors.Wrapf(port.ErrInvalid, "unknown table %q", name)
}

// leftOut tells a table a backup leaves out.
//
// A restored instance must not resurrect sessions: whoever held a cookie
// when the backup was taken would be signed in again, possibly after having
// been signed out or removed since. Users sign in again after a restore
// instead.
//
// Nor does it keep what the folders of the workspaces held: a restore does
// not write those files back, and a synchronisation would take every one of
// them for removed. Without it, the next write to a folder puts back the
// files that are missing, and a file on both sides is compared, never
// removed.
//
// Nor the public links: a restore would open again those revoked since.
func leftOut(t table) bool {
	switch t.typ {
	case reflect.TypeOf(model.Session{}), reflect.TypeOf(model.WorkspaceSyncEntry{}), reflect.TypeOf(model.Share{}), reflect.TypeOf(model.ShareContent{}):
		return true
	default:
		return false
	}
}

// BackupTables implements port.BackupStore. The order is the one of models,
// which already lists referenced types before the types that refer to them.
func (s *Store) BackupTables() []string {
	tables, err := s.tables()
	if err != nil {
		// The models are static: a parse failure is a programming error
		// that every test would already have hit.
		panic(err)
	}

	names := make([]string, 0, len(tables))
	for _, t := range tables {
		if !leftOut(t) {
			names = append(names, t.name)
		}
	}

	return names
}

// DumpTable implements port.BackupStore with keyset pagination on the
// primary key: each batch starts strictly after the last key of the
// previous one, so a row inserted while the dump runs is never read twice,
// and no batch depends on an offset into a table that may move. Row value
// comparisons, (a, b) > (?, ?), work on both SQLite and PostgreSQL.
func (s *Store) DumpTable(ctx context.Context, name string, batchSize int, fn func(rows []any) error) error {
	if batchSize <= 0 {
		return errors.Wrap(port.ErrInvalid, "batch size must be positive")
	}

	t, err := s.table(name)
	if err != nil {
		return err
	}

	columns := make([]string, len(t.pk))
	placeholders := make([]string, len(t.pk))
	for i, field := range t.pk {
		columns[i] = s.db.Statement.Quote(field.DBName)
		placeholders[i] = "?"
	}

	order := strings.Join(columns, ", ")
	after := fmt.Sprintf("(%s) > (%s)", order, strings.Join(placeholders, ", "))
	if len(columns) == 1 {
		after = columns[0] + " > ?"
	}

	var last []any

	for {
		query := s.db.WithContext(ctx).Order(order).Limit(batchSize)
		if last != nil {
			query = query.Where(after, last...)
		}

		batch := reflect.New(reflect.SliceOf(t.typ))
		if err := query.Find(batch.Interface()).Error; err != nil {
			return translate(err)
		}

		items := batch.Elem()
		if items.Len() == 0 {
			return nil
		}

		rows := make([]any, items.Len())
		for i := range rows {
			rows[i] = items.Index(i).Addr().Interface()
		}

		lastRow := items.Index(items.Len() - 1)
		last = make([]any, len(t.pk))
		for i, field := range t.pk {
			last[i], _ = field.ValueOf(ctx, lastRow)
		}

		if err := fn(rows); err != nil {
			return errors.WithStack(err)
		}

		if items.Len() < batchSize {
			return nil
		}
	}
}

// LoadTables implements port.BackupStore.
func (s *Store) LoadTables(ctx context.Context, wipe bool, fn func(loader port.TableLoader) error) error {
	tables, err := s.tables()
	if err != nil {
		return err
	}

	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if wipe {
			// Children before parents, in case a constraint appears
			// later between them.
			for i := len(models) - 1; i >= 0; i-- {
				if err := tx.Session(&gorm.Session{AllowGlobalUpdate: true}).Delete(models[i]).Error; err != nil {
					return err
				}
			}

			// The tables of the knowledge bases outlive their removal:
			// a forced restore empties them too.
			for _, name := range retiredTables {
				if tx.Migrator().HasTable(name) {
					if err := tx.Exec("DELETE FROM " + name).Error; err != nil {
						return err
					}
				}
			}
		} else {
			for _, m := range models {
				var count int64
				if err := tx.Model(m).Count(&count).Error; err != nil {
					return err
				}
				if count > 0 {
					return errors.Wrap(port.ErrConflict, "the database already holds data")
				}
			}
		}

		return fn(&loader{tx: tx, tables: tables})
	})

	return translate(err)
}

type loader struct {
	tx     *gorm.DB
	tables []table
}

func (l *loader) find(name string) (*table, error) {
	for i := range l.tables {
		if l.tables[i].name == name {
			return &l.tables[i], nil
		}
	}

	return nil, errors.Wrapf(port.ErrInvalid, "unknown table %q", name)
}

func (l *loader) NewRow(name string) (any, error) {
	t, err := l.find(name)
	if err != nil {
		return nil, err
	}

	return reflect.New(t.typ).Interface(), nil
}

// Insert keeps every column as it was dumped, including timestamps, since
// GORM only fills automatic timestamps that are zero.
func (l *loader) Insert(name string, rows []any) error {
	if len(rows) == 0 {
		return nil
	}

	t, err := l.find(name)
	if err != nil {
		return err
	}

	batch := reflect.MakeSlice(reflect.SliceOf(t.typ), 0, len(rows))
	for _, row := range rows {
		value := reflect.ValueOf(row)
		if value.Kind() != reflect.Pointer || value.Elem().Type() != t.typ {
			return errors.Wrapf(port.ErrInvalid, "row of type %T does not belong to table %q", row, name)
		}

		batch = reflect.Append(batch, value.Elem())
	}

	target := reflect.New(batch.Type())
	target.Elem().Set(batch)

	// Batches of 100 rows stay under the bound-parameter limits of both
	// SQLite and PostgreSQL whatever the width of the table.
	err = l.tx.CreateInBatches(target.Interface(), 100).Error
	if errors.Is(err, gorm.ErrDuplicatedKey) {
		return errors.Wrapf(port.ErrInvalid, "duplicate row in table %q", name)
	}

	return errors.WithStack(err)
}

var _ port.BackupStore = &Store{}
