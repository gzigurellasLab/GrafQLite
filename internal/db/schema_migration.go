package db

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const schemaMigrationsCatalogName = "schema-migrations.json"

// EditorMetadataName is the metadata entry of the web editor.
const EditorMetadataName = "manual.json"

// SchemaMigration is an ordered, application-owned schema change. Statements
// must be schema DDL; graph data writes are rejected by MigrateSingleFileSchema.
type SchemaMigration struct {
	Version    uint64
	Name       string
	Statements []string
}

type schemaMigrationState struct {
	Version uint64   `json:"version"`
	Applied []string `json:"applied,omitempty"`
}

// SchemaVersion reports the highest application schema migration applied to d.
// A database without the migration catalog is at version zero.
func (d *DB) SchemaVersion() (uint64, error) {
	state, err := loadSchemaMigrationState(d.schemaStore)
	if err != nil {
		return 0, err
	}
	return state.Version, nil
}

// MigrateSingleFileSchema applies ordered schema-only migrations to a native
// .gqlite database. The source must not be open by another process. A complete
// validated backup is written first; changes are applied to a copied database,
// then the new file replaces the source atomically. On any validation or DDL
// error the source remains untouched and the backup remains available.
func MigrateSingleFileSchema(path, backupPath string, migrations []SchemaMigration) error {
	if !strings.HasSuffix(path, ".gqlite") {
		return fmt.Errorf("schema migration requires a native .gqlite database")
	}
	if len(migrations) == 0 {
		return nil
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	backupPath, err = filepath.Abs(backupPath)
	if err != nil {
		return err
	}
	if path == backupPath {
		return fmt.Errorf("schema migration backup must differ from source")
	}
	if _, err := os.Stat(backupPath); err == nil {
		return fmt.Errorf("schema migration backup already exists: %s", backupPath)
	} else if !os.IsNotExist(err) {
		return err
	}

	source, err := OpenSingleFile(path)
	if err != nil {
		return err
	}
	current, err := source.SchemaVersion()
	if err != nil {
		_ = source.Close()
		return err
	}
	if err := validateSchemaMigrations(current, migrations); err != nil {
		_ = source.Close()
		return err
	}
	if err := source.Backup(backupPath); err != nil {
		_ = source.Close()
		return fmt.Errorf("create pre-migration backup: %w", err)
	}
	tmp := path + ".schema-migration.tmp"
	_ = os.Remove(tmp)
	if err := source.Backup(tmp); err != nil {
		_ = source.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("create migration working copy: %w", err)
	}
	if err := source.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}

	working, err := OpenSingleFile(tmp)
	if err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("open migration working copy: %w", err)
	}
	state := schemaMigrationState{Version: current}
	if loaded, loadErr := loadSchemaMigrationState(working.schemaStore); loadErr != nil {
		_ = working.Close()
		_ = os.Remove(tmp)
		return loadErr
	} else {
		state = loaded
	}
	for _, migration := range migrations {
		before := working.Stats()
		for _, statement := range migration.Statements {
			if _, err := working.Query(statement); err != nil {
				_ = working.Close()
				_ = os.Remove(tmp)
				return fmt.Errorf("schema migration %d (%s): %w", migration.Version, migration.Name, err)
			}
		}
		after := working.Stats()
		if before.Nodes != after.Nodes || before.Relationships != after.Relationships {
			_ = working.Close()
			_ = os.Remove(tmp)
			return fmt.Errorf("schema migration %d (%s) changed graph data", migration.Version, migration.Name)
		}
		state.Version = migration.Version
		state.Applied = append(state.Applied, migration.Name)
	}
	if err := persistSchemaMigrationState(working.schemaStore, state); err != nil {
		_ = working.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("persist schema migration state: %w", err)
	}
	if err := working.CheckIntegrity(); err != nil {
		_ = working.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("validate migrated database: %w", err)
	}
	if err := working.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("install migrated database: %w", err)
	}
	if err := syncSchemaMigrationDirectory(filepath.Dir(path)); err != nil {
		return fmt.Errorf("fsync migrated database directory: %w", err)
	}
	return nil
}

func validateSchemaMigrations(current uint64, migrations []SchemaMigration) error {
	seen := make(map[uint64]struct{}, len(migrations))
	want := current + 1
	for _, migration := range migrations {
		if migration.Version != want {
			return fmt.Errorf("schema migration versions must be contiguous: got %d, want %d", migration.Version, want)
		}
		if migration.Name == "" || len(migration.Statements) == 0 {
			return fmt.Errorf("schema migration %d must have a name and statements", migration.Version)
		}
		if _, ok := seen[migration.Version]; ok {
			return fmt.Errorf("duplicate schema migration version %d", migration.Version)
		}
		seen[migration.Version] = struct{}{}
		for _, statement := range migration.Statements {
			if !isSchemaDDL(statement) {
				return fmt.Errorf("schema migration %d contains non-DDL statement: %s", migration.Version, statement)
			}
		}
		want++
	}
	return nil
}

func isSchemaDDL(statement string) bool {
	upper := strings.ToUpper(strings.TrimSpace(statement))
	for _, prefix := range []string{
		"CREATE CONSTRAINT ", "DROP CONSTRAINT ",
		"CREATE INDEX ", "CREATE RANGE INDEX ", "CREATE TEXT INDEX ",
		"CREATE FULLTEXT INDEX ", "CREATE VECTOR INDEX ",
		"DROP INDEX ", "DROP FULLTEXT INDEX ", "DROP VECTOR INDEX ",
	} {
		if strings.HasPrefix(upper, prefix) {
			return true
		}
	}
	return false
}

func loadSchemaMigrationState(store schemaStore) (schemaMigrationState, error) {
	data, err := store.Load(schemaMigrationsCatalogName)
	if os.IsNotExist(err) {
		return schemaMigrationState{}, nil
	}
	if err != nil {
		return schemaMigrationState{}, err
	}
	var state schemaMigrationState
	if err := json.Unmarshal(data, &state); err != nil {
		return schemaMigrationState{}, fmt.Errorf("load schema migration state: %w", err)
	}
	return state, nil
}

func persistSchemaMigrationState(store schemaStore, state schemaMigrationState) error {
	sort.Strings(state.Applied)
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	return store.Save(schemaMigrationsCatalogName, data)
}

func syncSchemaMigrationDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	syncErr := dir.Sync()
	closeErr := dir.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}
