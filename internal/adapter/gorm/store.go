// Package gorm implements the stores on SQLite or PostgreSQL.
package gorm

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/ncruces/go-sqlite3/gormlite"
	"github.com/pkg/errors"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Store implements every store port on one database.
type Store struct {
	db *gorm.DB
}

// Open connects to the database a DSN designates and migrates its schema. A
// DSN starting with postgres:// or postgresql:// selects PostgreSQL; anything
// else is a SQLite file path, or ":memory:".
func Open(dsn string) (*Store, error) {
	var dialector gorm.Dialector

	switch {
	case strings.HasPrefix(dsn, "postgres://"), strings.HasPrefix(dsn, "postgresql://"):
		dialector = postgres.Open(dsn)
	default:
		if dsn != ":memory:" && !strings.HasPrefix(dsn, "file:") {
			if err := os.MkdirAll(filepath.Dir(dsn), 0o750); err != nil {
				return nil, errors.WithStack(err)
			}
			dsn = "file:" + dsn + "?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_txlock=immediate"
		}
		dialector = gormlite.Open(dsn)
	}

	db, err := gorm.Open(dialector, &gorm.Config{
		Logger:         logger.Default.LogMode(logger.Silent),
		TranslateError: true,
	})
	if err != nil {
		return nil, errors.WithStack(err)
	}

	if db.Name() == "sqlite" {
		// One writer at a time: SQLite serialises writes anyway, and a
		// single connection keeps an in-memory database alive and shared.
		sqlDB, err := db.DB()
		if err != nil {
			return nil, errors.WithStack(err)
		}
		sqlDB.SetMaxOpenConns(1)
	}

	store := &Store{db: db}
	if err := store.migrate(); err != nil {
		return nil, errors.WithStack(err)
	}

	return store, nil
}

func (s *Store) migrate() error {
	// The workspaces come first: the first steps start from them.
	if err := s.db.AutoMigrate(&model.Workspace{}); err != nil {
		return errors.WithStack(err)
	}

	if err := migrateOnboarding(s.db); err != nil {
		return err
	}

	return errors.WithStack(s.db.AutoMigrate(models...))
}

// models lists every persisted type. Each phase appends its own.
var models = []any{
	&model.User{},
	&model.Session{},
	&model.Role{},
	&model.AffiliationRuleSet{},
	&model.Policy{},
	&model.LLMProvider{},
	&model.LLMModel{},
	&model.UserProviderToken{},
	&model.AuditEntry{},
	&model.StorageLocation{},
	&model.ReadLocation{},
	&model.PluginObject{},
	&model.PluginObjectState{},
	&model.ObjectUse{},
	&model.PluginJob{},
	&model.Workspace{},
	&model.Revision{},
	&model.WorkspaceSyncEntry{},
	&model.WorkspaceTemplate{},
	&model.Turn{},
	&model.Message{},
	&model.Compaction{},
	&model.AgentState{},
	&model.Skill{},
	&model.ChatCommand{},
	&model.Interaction{},
	&model.Invocation{},
	&model.Extension{},
	&model.ExtensionFile{},
	&model.MCPServer{},
	&model.MCPTool{},
	&model.MCPCredential{},
	&model.ShellModule{},
	&model.ShellModuleCode{},
	&model.Definition{},
	&model.DefinitionSync{},
	&model.UserOnboarding{},
	&model.InstanceSetting{},
	&model.Share{},
	&model.ShareContent{},
}

// Close releases the database.
func (s *Store) Close() error {
	sqlDB, err := s.db.DB()
	if err != nil {
		return errors.WithStack(err)
	}

	return errors.WithStack(sqlDB.Close())
}

// Ping checks the database answers.
func (s *Store) Ping(ctx context.Context) error {
	sqlDB, err := s.db.DB()
	if err != nil {
		return errors.WithStack(err)
	}

	return errors.WithStack(sqlDB.PingContext(ctx))
}

// translate maps driver errors to the port sentinels.
func translate(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, gorm.ErrRecordNotFound):
		return errors.WithStack(port.ErrNotFound)
	case errors.Is(err, gorm.ErrDuplicatedKey):
		return errors.WithStack(port.ErrConflict)
	default:
		return errors.WithStack(err)
	}
}

var (
	_ port.IdentityStore  = &Store{}
	_ port.PolicyStore    = &Store{}
	_ port.LLMStore       = &Store{}
	_ port.AuditStore     = &Store{}
	_ port.WorkspaceStore = &Store{}
)
