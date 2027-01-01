package db

import (
	"path/filepath"
	"testing"
)

func expectNames(t *testing.T, database *DB, want bool, label, relationshipType, property string) {
	t.Helper()
	if got := database.HasLabel(label); got != want {
		t.Errorf("HasLabel(%q) = %v", label, got)
	}
	if got := database.HasRelationshipType(relationshipType); got != want {
		t.Errorf("HasRelationshipType(%q) = %v", relationshipType, got)
	}
	if got := database.HasPropertyKey(property); got != want {
		t.Errorf("HasPropertyKey(%q) = %v", property, got)
	}
}

func queryAll(t *testing.T, database *DB, queries ...string) {
	t.Helper()
	for _, query := range queries {
		if _, err := database.Query(query); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
}

func TestDatabaseKnowsNamesOfItsData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "names.db")
	database, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	expectNames(t, database, false, "A", "R", "x")
	queryAll(t, database, "CREATE (:A {x: 1})-[:R {w: 1}]->(:A)")
	expectNames(t, database, true, "A", "R", "x")
	expectNames(t, database, true, "A", "R", "w")
	expectNames(t, database, false, "a", "r", "X")
	queryAll(t, database, "MATCH (n:A) SET n:Added, n.added = 1")
	expectNames(t, database, true, "Added", "R", "added")
	database.Close()

	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	expectNames(t, reopened, true, "Added", "R", "added")
	expectNames(t, reopened, false, "None", "None", "none")
}

func TestDatabaseKnowsNamesAfterTheirRemoval(t *testing.T) {
	database := openTestDB(t)
	defer database.Close()
	queryAll(t, database, "CREATE (:A {x: 1})-[:R]->(:A)", "MATCH (n) DETACH DELETE n")
	expectNames(t, database, true, "A", "R", "x")
}

func TestDatabaseKnowsNamesOfItsSchema(t *testing.T) {
	database := openTestDB(t)
	defer database.Close()
	queryAll(t, database,
		"CREATE INDEX FOR (n:Indexed) ON (n.a, n.b)",
		"CREATE INDEX FOR ()-[r:LINKED]-() ON (r.since)",
		"CREATE CONSTRAINT FOR (n:Limited) REQUIRE n.id IS UNIQUE",
		"CREATE CONSTRAINT FOR ()-[r:LIMITED]-() REQUIRE r.id IS UNIQUE",
		"CREATE FULLTEXT INDEX FOR (n:Text|Note) ON EACH [n.title, n.body]",
		"CREATE VECTOR INDEX FOR (n:Embedded) ON (n.vector) OPTIONS {indexConfig: {`vector.dimensions`: 3, `vector.similarity_function`: 'cosine'}}",
	)
	expectNames(t, database, true, "Indexed", "LINKED", "a")
	expectNames(t, database, true, "Limited", "LIMITED", "b")
	expectNames(t, database, true, "Note", "LINKED", "body")
	expectNames(t, database, true, "Embedded", "LINKED", "vector")
	expectNames(t, database, true, "Text", "LINKED", "since")
	expectNames(t, database, false, "LINKED", "Indexed", "Text")

	queryAll(t, database, "CALL db.createLabel('Made')", "CALL db.createRelationshipType('MADE')", "CALL db.createProperty('made')")
	expectNames(t, database, true, "Made", "MADE", "made")
}

func TestDatabaseKnowsNamesOfOpenTransactions(t *testing.T) {
	database := openTestDB(t)
	defer database.Close()
	transaction := database.BeginWorking()
	defer database.ReleaseWorkingTxnLocks(transaction)
	id, err := transaction.Work.AddNode([]string{"Pending"}, map[string]any{"pending": int64(1)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := transaction.Work.AddRel("PENDING", id, id, nil); err != nil {
		t.Fatal(err)
	}
	if err := database.LockWorkingTxnWrites(transaction, nil); err != nil {
		t.Fatal(err)
	}
	expectNames(t, database, true, "Pending", "PENDING", "pending")
}
