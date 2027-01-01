package boltserver

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

func TestDatabaseNameCaseInSessions(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	server := NewServerWithManagerAndAuth(manager, "test", "neo4j", "password")
	run := func(role, session, query string) string {
		cs := &connState{principal: "someone", roles: []string{role}, helloComplete: true, database: "neo4j"}
		if role == "admin" {
			cs.principal = "neo4j"
		}
		if err := server.selectDatabase(cs, map[string]any{"db": session}); err != nil {
			return boltErrorCode(err)
		}
		params := cypher.Params{}
		command, restore, err := server.selectCommandDatabase(cs, query)
		if err != nil {
			return boltErrorCode(err)
		}
		defer restore()
		if err := server.authorizeQueryWithParams(cs, command, params); err != nil {
			return "refused"
		}
		result, err := server.executeQuery(cs, command, params)
		if err != nil {
			return boltErrorCode(err)
		}
		return fmt.Sprint(result.Rows)
	}
	const name = "CALL db.info() YIELD name RETURN name"
	for _, step := range []struct{ role, session, query, want string }{
		{"admin", "SYSTEM", "CREATE DATABASE Sales", "[]"},
		{"admin", "GQL", "SHOW DATABASE SALES YIELD name", "[[sales]]"},
		{"admin", "SALES", name, "[[sales]]"},
		{"admin", "Gql", "USE SALES " + name, "[[sales]]"},
		{"admin", "Gql", name, "[[neo4j]]"},
		{"admin", "neo4j", "USE SALES CREATE INDEX i FOR (n:T) ON (n.a)", "[]"},
		{"admin", "sales", "SHOW INDEXES YIELD name WHERE name = 'i'", "[[i]]"},
		{"admin", "nope", name, "Neo.ClientError.Database.DatabaseNotFound"},
		{"admin", "neo4j", "CREATE ROLE limited", "[]"},
		{"admin", "neo4j", "GRANT ACCESS ON DATABASE * TO limited", "[]"},
		{"admin", "neo4j", "GRANT MATCH {*} ON GRAPH * TO limited", "[]"},
		{"admin", "neo4j", "DENY ACCESS ON DATABASE SaLeS TO limited", "[]"},
		{"limited", "GQL", name, "[[neo4j]]"},
		{"limited", "sales", name, "refused"},
		{"limited", "SALES", name, "refused"},
		{"limited", "neo4j", "USE SALES " + name, "refused"},
		{"limited", "neo4j", "USE SALES SHOW INDEXES", "Neo.ClientError.Security.Forbidden"},
	} {
		if got := run(step.role, step.session, step.query); got != step.want {
			t.Errorf("%s on %s: %s: %s, want %s", step.role, step.session, step.query, got, step.want)
		}
	}
}
