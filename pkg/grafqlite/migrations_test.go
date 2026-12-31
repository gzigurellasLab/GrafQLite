package grafqlite_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/pkg/grafqlite"
)

func TestMigrateSchema(t *testing.T) {
	database := open(t)
	migrations := []grafqlite.SchemaMigration{
		{Version: 1, Name: "people", Statements: []string{"CREATE CONSTRAINT person FOR (p:Person) REQUIRE p.id IS UNIQUE"}},
	}
	for range 2 {
		if err := database.MigrateSchema(migrations); err != nil {
			t.Fatal(err)
		}
		if version, err := database.SchemaVersion(); err != nil || version != 1 {
			t.Fatalf("version %d, %v", version, err)
		}
	}
	migrations = append(migrations, grafqlite.SchemaMigration{Version: 2, Name: "names", Statements: []string{
		"CREATE INDEX name FOR (p:Person) ON (p.name)", "CREATE INDEX age FOR (p:Person)\nWHERE (p.age)",
	}})
	err := database.MigrateSchema(migrations)
	var got *grafqlite.Error
	if !errors.As(err, &got) || got.Code != "Neo.ClientError.Statement.SyntaxError" || got.Line != 2 ||
		!strings.HasPrefix(err.Error(), "schema migration 2 (names): statement 2: Invalid input 'WHERE'") {
		t.Errorf("%v: %+v", err, got)
	}
	if version, _ := database.SchemaVersion(); version != 1 {
		t.Errorf("version %d after an error", version)
	}
	if rows := rowOf(t, database, "SHOW INDEXES YIELD name WHERE name IN ['name', 'age'] RETURN count(*)", nil); rows[0] != int64(0) {
		t.Errorf("%v indexes after an error", rows[0])
	}
}
