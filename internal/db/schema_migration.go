package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

const schemaMigrationsCatalogName = "schema-migrations.json"

// EditorMetadataName is the metadata entry of the web editor.
const EditorMetadataName = "manual.json"

// SchemaMigration is a step in the history of a schema that belongs to an
// application. The versions count from 1.
type SchemaMigration struct {
	Version    uint64
	Name       string
	Statements []string // schema commands, such as CREATE INDEX
}

// appliedMigrations are the names of the migrations of a database. The first
// one has version 1.
type appliedMigrations struct {
	Version uint64   `json:"version"`
	Applied []string `json:"applied,omitempty"`
}

func loadAppliedMigrationsFrom(store schemaStore) (applied appliedMigrations, err error) {
	data, err := store.Load(schemaMigrationsCatalogName)
	if errors.Is(err, os.ErrNotExist) {
		return applied, nil
	}
	if err == nil {
		err = json.Unmarshal(data, &applied)
	}
	if err == nil && applied.Version != uint64(len(applied.Applied)) {
		err = fmt.Errorf("version %d has %d names", applied.Version, len(applied.Applied))
	}
	if err != nil {
		return applied, fmt.Errorf("load the schema migrations: %w", err)
	}
	return applied, nil
}

func persistAppliedMigrationsTo(store schemaStore, applied appliedMigrations) error {
	data, err := json.MarshalIndent(applied, "", "  ")
	if err != nil {
		return err
	}
	return store.Save(schemaMigrationsCatalogName, data)
}

// SchemaVersion returns the version of the last migration of MigrateSchema, or
// 0.
func (d *DB) SchemaVersion() (uint64, error) {
	d.constraintsMu.RLock()
	defer d.constraintsMu.RUnlock()
	return d.migrations.Version, nil
}

// MigrateSingleFileSchema makes a backup of a .gqlite file that is not open and
// then applies migrations to the file.
func MigrateSingleFileSchema(path, backupPath string, migrations []SchemaMigration) (err error) {
	if err := checkMigrations(migrations); err != nil {
		return err
	}
	if _, err := os.Stat(path); err != nil {
		return err
	}
	d, err := OpenSingleFile(path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, d.Close()) }()
	if err := d.Backup(backupPath); err != nil {
		return fmt.Errorf("create the backup before the migration: %w", err)
	}
	return d.MigrateSchema(migrations)
}

// MigrateSchema applies the migrations that the database does not have yet, in
// one transaction: after an error it has the schema from before. The migrations
// that it has already need the same names.
func (d *DB) MigrateSchema(migrations []SchemaMigration) error {
	if err := checkMigrations(migrations); err != nil {
		return err
	}
	for {
		err := d.migrateSchema(migrations)
		if !errors.Is(err, storage.ErrConflict) {
			return err
		}
		time.Sleep(time.Millisecond) // another command changed the schema
	}
}

func checkMigrations(migrations []SchemaMigration) error {
	for i, migration := range migrations {
		if migration.Version == 0 {
			return errors.New("schema migration 0: the versions begin with 1")
		}
		if i != 0 && migration.Version != migrations[i-1].Version+1 {
			return fmt.Errorf("schema migration %d follows %d", migration.Version, migrations[i-1].Version)
		}
		if migration.Name == "" || len(migration.Statements) == 0 {
			return fmt.Errorf("schema migration %d needs a name and statements", migration.Version)
		}
		for number, statement := range migration.Statements {
			if !schemaCommandRE.MatchString(commandText(statement)) {
				return &MigrationError{migration, number, errors.New("it is not a schema command")}
			}
		}
	}
	return nil
}

// MigrationError is the error of a statement of a migration.
type MigrationError struct {
	Migration SchemaMigration
	Statement int // its index
	Err       error
}

func (e *MigrationError) Error() string { return e.In(e.Err).Error() }
func (e *MigrationError) Unwrap() error { return e.Err }

// In returns an error in place of Err with the text of the migration.
func (e *MigrationError) In(err error) error {
	return fmt.Errorf("schema migration %d (%s): statement %d: %w", e.Migration.Version, e.Migration.Name, e.Statement+1, err)
}

func (d *DB) migrateSchema(migrations []SchemaMigration) error {
	txn := d.BeginWorking()
	defer d.ReleaseWorkingTxnLocks(txn)
	txn.schema = d.newWorkingSchema(txn)
	applied := &txn.schema.view.migrations
	for _, migration := range migrations {
		if migration.Version <= applied.Version {
			if name := applied.Applied[migration.Version-1]; name != migration.Name {
				return fmt.Errorf("schema migration %d (%s) was applied as %q", migration.Version, migration.Name, name)
			}
			continue
		}
		if migration.Version != applied.Version+1 {
			return fmt.Errorf("schema migration %d follows %d, the version of the database", migration.Version, applied.Version)
		}
		for number, statement := range migration.Statements {
			if _, err := d.QueryWorkingCommand(txn, statement, nil); err != nil {
				return &MigrationError{migration, number, err}
			}
		}
		// The list belongs to the committed schema too.
		applied.Applied = append(applied.Applied[:len(applied.Applied):len(applied.Applied)], migration.Name)
		applied.Version = migration.Version
	}
	if applied.Version == txn.schema.base.migrations.Version {
		return nil
	}
	return d.CommitWorking(txn)
}
