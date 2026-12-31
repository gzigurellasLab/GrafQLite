package boltserver

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// USE selects the database of a schema or SHOW command, and its privileges.
func TestUseBeforeSchemaCommands(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("other"); err != nil {
		t.Fatal(err)
	}
	server := NewServerWithManagerAndAuth(manager, "test", "neo4j", "password")
	var user, role string
	run := func(query string, transaction bool) string {
		t.Helper()
		cs := &connState{principal: user, roles: []string{role}, database: "neo4j", helloComplete: true}
		if transaction {
			database, err := manager.Get("neo4j")
			if err != nil {
				t.Fatal(err)
			}
			cs.txn = database.BeginWorking()
			defer func() { database.ReleaseWorkingTxnLocks(cs.txn) }()
		}
		params := cypher.Params{}
		var result *cypher.Result
		command, restore, err := server.selectCommandDatabase(cs, query)
		if err == nil {
			if err = server.authorizeQueryWithParams(cs, command, params); err == nil {
				result, err = server.executeQuery(cs, command, params)
			}
			restore()
		}
		if cs.database != "neo4j" {
			t.Errorf("%s: the session moved to %s", query, cs.database)
		}
		if err != nil {
			return boltErrorCode(err)
		}
		return fmt.Sprint(result.Rows)
	}
	const names = "SHOW INDEXES YIELD name, type WHERE type <> 'LOOKUP' RETURN name"
	user, role = "neo4j", "admin"
	for _, step := range []struct {
		query, want string
		transaction bool
	}{
		{"USE other CREATE INDEX i FOR (n:T) ON (n.a)", "[]", false},
		{names, "[]", false},
		{"USE other " + names, "[[i]]", false},
		{"USE `other` " + names, "[[i]]", false},
		{"PROFILE USE other /* c */ " + names, "[[i]]", false},
		{"EXPLAIN USE other DROP INDEX i", "[]", false},
		{"CYPHER 5 USE other DROP INDEX i", "[]", false},
		{"USE other " + names, "[]", false},
		{"PROFILE USE other CREATE CONSTRAINT c FOR (n:T) REQUIRE n.a IS UNIQUE", "[]", false},
		{"USE other SHOW CONSTRAINTS YIELD name", "[[c]]", false},
		{"PROFILE " + names, "[]", false},
		{"USE neo4j CREATE INDEX i FOR (n:T) ON (n.a)", "[]", true},
		{"PROFILE " + names, "[]", true},
		{"USE nope CREATE INDEX i FOR (n:T) ON (n.a)", "Neo.ClientError.Database.DatabaseNotFound", false},
		{"USE nope CREATE INDEX i FOR (n:T) ON (n.a)", "Neo.ClientError.Database.DatabaseNotFound", true},
		{"USE other CREATE INDEX i FOR (n:T) ON (n.a)", "Neo.ClientError.Statement.ExecutionFailed", true},
		{"USE other SHOW DATABASES", "Neo.ClientError.Statement.SyntaxError", false},
		{"USE other CREATE USER x SET PASSWORD 'password12'", "Neo.ClientError.Statement.SyntaxError", false},
		{"CREATE ROLE one", "[]", false},
		{"GRANT ACCESS ON DATABASE * TO one", "[]", false},
		{"GRANT INDEX MANAGEMENT ON DATABASE neo4j TO one", "[]", false},
		{"CREATE ROLE none", "[]", false},
		{"GRANT ACCESS ON DATABASE neo4j TO none", "[]", false},
		{"GRANT INDEX MANAGEMENT ON DATABASE * TO none", "[]", false},
	} {
		if got := run(step.query, step.transaction); got != step.want {
			t.Errorf("%s: %s, want %s", step.query, got, step.want)
		}
	}
	user, role = "someone", "one"
	if got := run("USE neo4j CREATE INDEX allowed FOR (n:T) ON (n.b)", false); got != "[]" {
		t.Errorf("an allowed index: %s", got)
	}
	for _, role = range []string{"one", "none"} {
		for _, prefix := range []string{"", "PROFILE ", "CYPHER 5 "} {
			if got := run(prefix+"USE other CREATE INDEX denied FOR (n:T) ON (n.b)", false); got == "[]" {
				t.Errorf("%s creates an index on other", role)
			}
		}
	}
	user, role = "neo4j", "admin"
	if got := run("USE other SHOW INDEXES YIELD name WHERE name = 'denied'", false); got != "[]" {
		t.Errorf("a denied index exists: %s", got)
	}
	for query, want := range map[string]string{"USE other SHOW CONSTRAINTS YIELD name": "[[c]]", "PROFILE USE other SHOW CONSTRAINTS YIELD name": "[[c]]"} {
		if result, err := manager.QueryParams("neo4j", query, nil); err != nil || fmt.Sprint(result.Rows) != want {
			t.Errorf("manager: %s: %v %v", query, result, err)
		}
	}
}
