package boltserver

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

func TestNumberOfDatabasesIsLimited(t *testing.T) {
	run := compositeServer(t) // films neo4j new old system
	const setting = "dbms.max_databases="
	if err := cypher.SetAtStartup(setting + "6"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := cypher.SetAtStartup(setting + "100"); err != nil {
			t.Fatal(err)
		}
	})
	refused := func(name string) string {
		return "Neo4jError: Neo.DatabaseError.Database.DatabaseLimitReached (Failed to create the specified database '" + name +
			"':  The total limit of databases is already reached. To create more you need to either drop databases or change the limit via the config setting 'dbms.max_databases')"
	}
	for _, test := range []struct{ query, want string }{
		{"SHOW SETTING 'dbms.max_databases' YIELD value", "6"},
		{"BEGIN CREATE DATABASE a; CREATE DATABASE b", "; " + refused("b")},
		{"CREATE DATABASE a", ""},
		{"CREATE DATABASE B", refused("b")},
		{"CREATE COMPOSITE DATABASE b", refused("b")},
		{"CREATE DATABASE a IF NOT EXISTS", ""},
		{"CREATE OR REPLACE DATABASE a", ""},
		{"CREATE OR REPLACE DATABASE b", refused("b")},
		{"CREATE ALIAS b FOR DATABASE a", ""},
		{"DROP ALIAS b FOR DATABASE", ""},
		{"STOP DATABASE a", ""},
		{"CREATE DATABASE b", refused("b")},
		{"BEGIN DROP DATABASE a; CREATE DATABASE b", "; "},
		{"SHOW DATABASES YIELD name RETURN count(*)", "6"},
	} {
		if got := run("system", test.query); got != test.want {
			t.Errorf("%s:\n got %s\nwant %s", test.query, got, test.want)
		}
	}
}
