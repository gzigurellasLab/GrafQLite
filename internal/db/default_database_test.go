package db

import (
	"os"
	"path/filepath"
	"testing"
)

func openManager(t *testing.T, root string) *Manager {
	t.Helper()
	manager, err := OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { manager.Close() })
	return manager
}

func databaseOf(t *testing.T, manager *Manager, name string) string {
	t.Helper()
	result, err := manager.QueryParams(name, "CALL db.info() YIELD name RETURN name", nil)
	if err != nil {
		t.Fatalf("database %s: %v", name, err)
	}
	return result.Rows[0][0].(string)
}

func TestNameOfTheFirstDatabase(t *testing.T) {
	root := t.TempDir()
	manager := openManager(t, root)
	for _, name := range []string{"neo4j", "gql", "GQL"} {
		if got := databaseOf(t, manager, name); got != "neo4j" {
			t.Errorf("%s selects %s", name, got)
		}
	}

	// A database can take the former name, also in the next session.
	if err := manager.Create("gql"); err != nil {
		t.Fatal(err)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	manager = openManager(t, root)
	if manager.DefaultName() != "neo4j" || databaseOf(t, manager, "gql") != "gql" {
		t.Errorf("default %s, gql selects %s", manager.DefaultName(), databaseOf(t, manager, "gql"))
	}
}

func TestFirstDatabaseOfVersion01KeepsItsName(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".databases"), 0o755); err != nil {
		t.Fatal(err)
	}
	d, err := Open(filepath.Join(root, ".databases", "gql.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	mustQuery(t, d, "CREATE (:Kept)")
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	manager := openManager(t, root)
	if manager.DefaultName() != "gql" || databaseOf(t, manager, "neo4j") != "gql" {
		t.Errorf("default %s, neo4j selects %s", manager.DefaultName(), databaseOf(t, manager, "neo4j"))
	}
	if manager.Exists("neo4j") {
		t.Error("the name neo4j is still free")
	}
}
