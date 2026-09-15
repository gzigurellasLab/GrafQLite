package grafqlite_test

import (
	"path/filepath"
	"testing"

	"github.com/gzigurella/GrafQLite/pkg/grafqlite"
)

func TestPublicAPIQueryAndPersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "public.gqlite")
	database, err := grafqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := database.Query(`CREATE (:Person {name: "Alice"})`); err != nil {
		t.Fatal(err)
	}
	result, err := database.Query(`MATCH (p:Person) RETURN p.name`)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Columns) != 1 || result.Columns[0] != "p.name" {
		t.Fatalf("unexpected columns: %#v", result.Columns)
	}
	if len(result.Rows) != 1 || result.Rows[0][0] != "Alice" {
		t.Fatalf("unexpected rows: %#v", result.Rows)
	}
	if got := database.Stats().Nodes; got != 1 {
		t.Fatalf("node count = %d, want 1", got)
	}
	if err := database.CheckIntegrity(); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := grafqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if got := reopened.Stats().Nodes; got != 1 {
		t.Fatalf("reopened node count = %d, want 1", got)
	}
}

func TestPublicAPIQueryParams(t *testing.T) {
	database, err := grafqlite.Open(filepath.Join(t.TempDir(), "params.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	if _, err := database.Query(`CREATE (:Person {name: "Alice"})`); err != nil {
		t.Fatal(err)
	}
	result, err := database.QueryParams(
		`MATCH (p:Person) WHERE p.name = $name RETURN p.name`,
		grafqlite.Params{"name": "Alice"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Rows) != 1 || result.Rows[0][0] != "Alice" {
		t.Fatalf("unexpected parameterized result: %#v", result.Rows)
	}
}
