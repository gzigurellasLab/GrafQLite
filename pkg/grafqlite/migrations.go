package grafqlite

import (
	"errors"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// SchemaMigration is a step in the history of the schema of an application.
type SchemaMigration struct {
	Version    uint64 // 1 for the first one, then one more each time
	Name       string
	Statements []string // schema commands, such as CREATE INDEX
}

// MigrateSchema applies the migrations that the database does not have yet, all
// or none of them. Give it all migrations of the application each time that it
// starts. Those that the database has already must keep their names. An error
// of a statement has an Error.
func (d *DB) MigrateSchema(migrations []SchemaMigration) error {
	steps := make([]db.SchemaMigration, len(migrations))
	for i, migration := range migrations {
		steps[i] = db.SchemaMigration(migration)
	}
	err := d.inner.MigrateSchema(steps)
	var failed *db.MigrationError
	if errors.As(err, &failed) {
		return failed.In(queryError(failed.Err, failed.Migration.Statements[failed.Statement]))
	}
	return err
}

// SchemaVersion returns the version of the last migration that MigrateSchema
// applied, or 0.
func (d *DB) SchemaVersion() (uint64, error) { return d.inner.SchemaVersion() }
