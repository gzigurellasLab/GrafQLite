package db

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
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

func TestMigrateSchema(t *testing.T) {
	first := SchemaMigration{Version: 1, Name: "people", Statements: []string{
		"CREATE CONSTRAINT person FOR (n:Person) REQUIRE n.id IS UNIQUE", "CREATE INDEX name FOR (n:Person) ON (n.name)",
	}}
	second := SchemaMigration{Version: 2, Name: "search", Statements: []string{
		"DROP INDEX name", "/* new */ CYPHER 25 CREATE FULLTEXT INDEX name FOR (n:Person) ON EACH [n.name]",
	}}
	bothPaths(t, func(t *testing.T, path string) {
		d, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		expect := func(version uint64, names string) {
			t.Helper()
			if got := schemaNames(t, d, nil); got != names || versionOf(t, d) != version {
				t.Errorf("version %d with %q, want %d with %q", versionOf(t, d), got, version, names)
			}
		}
		migrate := func(migrations ...SchemaMigration) {
			t.Helper()
			if err := d.MigrateSchema(migrations); err != nil {
				t.Fatal(err)
			}
		}
		expect(0, "")
		mustQuery(t, d, "CREATE (:Person {id: 1, name: 'Ada'})")
		migrate()
		migrate(first)
		expect(1, "name person person")
		migrate(first) // nothing to do
		migrate(first, second)
		expect(2, "name person person")
		if got := rowsOf(t, d, "SHOW INDEXES YIELD name, type WHERE name = 'name' RETURN type"); fmt.Sprint(got) != "[[FULLTEXT]]" {
			t.Errorf("type of the index: %v", got)
		}
		migrate(second) // the older ones are not necessary

		index := func(version uint64, name string, statements ...string) SchemaMigration {
			return SchemaMigration{Version: version, Name: name, Statements: statements}
		}
		const good = "CREATE INDEX other FOR (n:Person) ON (n.age)"
		for want, migrations := range map[string][]SchemaMigration{
			"migration 4 follows 2":                 {index(4, "x", good)},
			"migration 5 follows 3":                 {index(3, "x", good), index(5, "y", good)},
			"migration 0":                           {index(0, "x", good)},
			"needs a name":                          {index(3, "", good)},
			"needs a name and statements":           {index(3, "x")},
			"is not a schema command":               {index(3, "x", good, "CREATE (:Person)")},
			"was applied as \"search\"":             {first, index(2, "other", good), index(3, "x", good)},
			"schema migration 4 (y): statement 2: ": {index(3, "x", good), index(4, "y", "CREATE INDEX third FOR (n:Person) ON (n.b)", good)},
		} {
			if err := d.MigrateSchema(migrations); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("error %v, want %s", err, want)
			}
			expect(2, "name person person")
		}
		mustQuery(t, d, "CREATE (:Person {id: 2, name: 'Ada'})")
		if err := d.MigrateSchema([]SchemaMigration{index(3, "x", good, "CREATE CONSTRAINT two FOR (n:Person) REQUIRE n.name IS UNIQUE")}); err == nil {
			t.Error("a constraint that the data breaks")
		}
		expect(2, "name person person")
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		if d, err = Open(path); err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		expect(2, "name person person")
		if err := d.SetReadOnly(true); err != nil {
			t.Fatal(err)
		}
		migrate(first, second)
		if err := d.MigrateSchema([]SchemaMigration{index(3, "x", good)}); err == nil {
			t.Error("a read-only database is migrated")
		}
	})
}

// Programs that start at the same time apply a migration once.
func TestMigrateSchemaAtTheSameTime(t *testing.T) {
	bothFormats(t, func(t *testing.T, d *DB) {
		var migrations []SchemaMigration
		var group sync.WaitGroup
		for version := uint64(1); version <= 5; version++ {
			migrations = append(migrations, SchemaMigration{Version: version, Name: fmt.Sprint(version), Statements: []string{fmt.Sprintf("CREATE INDEX i%d FOR (n:T) ON (n.p%d)", version, version)}})
			for range 4 {
				until := slices.Clone(migrations)
				group.Go(func() {
					if err := d.MigrateSchema(until); err != nil {
						t.Error(err)
					}
				})
			}
		}
		group.Wait()
		if got := schemaNames(t, d, nil); got != "i1 i2 i3 i4 i5" || versionOf(t, d) != 5 {
			t.Errorf("version %d with %q", versionOf(t, d), got)
		}
	})
}

func versionOf(t *testing.T, d *DB) uint64 {
	t.Helper()
	version, err := d.SchemaVersion()
	if err != nil {
		t.Fatal(err)
	}
	return version
}
