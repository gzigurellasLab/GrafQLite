package db

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestLegacySchemaCatalogsMigrateToVersionedEnvelope(t *testing.T) {
	root := t.TempDir()
	legacy := map[string]any{
		"constraints.json":      []uniqueConstraint{{Name: "person_name", Label: "Person", Property: "name"}},
		"indexes.json":          []propertyIndex{{Name: "person_name_idx", Label: "Person", Property: "name", Type: "RANGE", EntityType: "NODE"}},
		"fulltext_indexes.json": []graph.FulltextIndex{{Name: "people", Labels: []string{"Person"}, Properties: []string{"name"}}},
		"vector_indexes.json":   []graph.VectorIndex{{Name: "embeddings", Label: "Person", Property: "embedding", Dimensions: 2, Similarity: "cosine"}},
	}
	for name, value := range legacy {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	d, err := Open(root)
	if err != nil {
		t.Fatalf("open legacy schema catalogs: %v", err)
	}
	defer d.Close() //nolint:errcheck
	for name := range legacy {
		data, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(strings.TrimSpace(string(data)), "{\n  \"version\"") {
			t.Fatalf("%s was not migrated to a versioned envelope: %s", name, data)
		}
	}
	if err := d.CheckIntegrity(); err != nil {
		t.Fatalf("migrated schema catalogs failed integrity check: %v", err)
	}
}

func TestFutureSchemaCatalogVersionFailsClosed(t *testing.T) {
	root := t.TempDir()
	data := []byte(`{"version":99,"entries":[]}`)
	if err := os.WriteFile(filepath.Join(root, "constraints.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(root); err == nil || !strings.Contains(err.Error(), "unsupported catalog version") {
		t.Fatalf("Open error = %v, want unsupported catalog version", err)
	}
}

func TestUserSchemaMigrationCommandsRemainUnsupported(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "schema.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close() //nolint:errcheck
	for _, query := range []string{
		"MIGRATE SCHEMA TO 1",
		"CALL db.schema.migrate()",
	} {
		if _, err := d.Query(query); err == nil {
			t.Fatalf("unsupported schema migration command was accepted: %s", query)
		}
	}
}

func TestMigrateSingleFileSchemaAppliesDDLAndKeepsBackup(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "graph.gqlite")
	backup := filepath.Join(root, "graph-before-v1.gqlite")

	d, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (n:Person {name: "Alice"})`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	err = MigrateSingleFileSchema(path, backup, []SchemaMigration{{
		Version:    1,
		Name:       "person-name-index",
		Statements: []string{`CREATE INDEX person_name FOR (n:Person) ON (n.name)`},
	}})
	if err != nil {
		t.Fatal(err)
	}

	migrated, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	version, err := migrated.SchemaVersion()
	if err != nil || version != 1 {
		t.Fatalf("migrated schema version = %d, err=%v", version, err)
	}
	if migrated.Stats().Nodes != 1 {
		t.Fatalf("migrated graph stats = %+v", migrated.Stats())
	}
	if err := migrated.CheckIntegrity(); err != nil {
		t.Fatal(err)
	}
	indexes, err := migrated.Query(`SHOW INDEXES YIELD name WHERE name = "person_name" RETURN name`)
	if err != nil || indexes.RowCount() != 1 {
		t.Fatalf("migrated index rows=%+v err=%v", indexes, err)
	}
	if err := migrated.Close(); err != nil {
		t.Fatal(err)
	}

	preMigration, err := OpenSingleFile(backup)
	if err != nil {
		t.Fatal(err)
	}
	defer preMigration.Close() //nolint:errcheck
	version, err = preMigration.SchemaVersion()
	if err != nil || version != 0 {
		t.Fatalf("backup schema version = %d, err=%v", version, err)
	}
	if preMigration.Stats().Nodes != 1 {
		t.Fatalf("backup graph stats = %+v", preMigration.Stats())
	}
}

func TestMigrateSingleFileSchemaFailureLeavesSourceUntouched(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "graph.gqlite")
	backup := filepath.Join(root, "graph-before-failed-v1.gqlite")

	d, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (n:Person {name: "Alice"})`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	err = MigrateSingleFileSchema(path, backup, []SchemaMigration{{
		Version: 1,
		Name:    "broken-index",
		Statements: []string{
			`CREATE INDEX broken FOR (n:Person) ON (n.name)`,
			`CREATE INDEX broken FOR (n:Person) ON (n.name) malformed`,
		},
	}})
	if err == nil {
		t.Fatal("expected malformed schema DDL to fail")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(original) {
		t.Fatal("failed schema migration modified the source file")
	}
	if _, err := os.Stat(path + ".schema-migration.tmp"); !os.IsNotExist(err) {
		t.Fatalf("migration temporary file still exists: %v", err)
	}
	backupDB, err := OpenSingleFile(backup)
	if err != nil {
		t.Fatal(err)
	}
	defer backupDB.Close() //nolint:errcheck
	if backupDB.Stats().Nodes != 1 {
		t.Fatalf("failed migration backup stats = %+v", backupDB.Stats())
	}
}

func TestMigrateSingleFileSchemaRejectsDataWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "graph.gqlite")
	d, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if err := MigrateSingleFileSchema(path, filepath.Join(t.TempDir(), "backup.gqlite"), []SchemaMigration{{
		Version:    1,
		Name:       "data-write",
		Statements: []string{`CREATE (:Unexpected)`},
	}}); err == nil {
		t.Fatal("expected data-writing migration to be rejected")
	}
}
