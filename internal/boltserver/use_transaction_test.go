package boltserver

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// USE with the transaction's own database is part of the transaction.
func TestUseOwnDatabaseInTransaction(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	managed, err := manager.Get("neo4j")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, use string
		server    *Server
		graph     *db.DB
	}{
		{"one database", "neo4j", NewServerWithAuth(database, "test", "neo4j", "password"), database},
		{"manager", "neo4j", NewServerWithManagerAndAuth(manager, "test", "neo4j", "password"), managed},
		{"alias", "same", NewServerWithManagerAndAuth(manager, "test", "neo4j", "password"), managed},
	} {
		t.Run(test.name, func(t *testing.T) {
			run := func(cs *connState, query string) string {
				t.Helper()
				result, err := test.server.executeQuery(cs, query, cypher.Params{})
				if err != nil {
					return boltErrorCode(err)
				}
				return fmt.Sprint(result.Rows)
			}
			open := func() *connState {
				return &connState{principal: "neo4j", roles: []string{"admin"}, database: "neo4j"}
			}
			if test.name == "alias" {
				run(open(), "CREATE ALIAS same FOR DATABASE neo4j")
			}
			run(open(), "MATCH (n) DETACH DELETE n")
			cs := open()
			cs.txn = test.graph.BeginWorking()
			defer func() { test.graph.ReleaseWorkingTxnLocks(cs.txn) }()
			for _, step := range []struct{ query, want string }{
				{"CREATE (:T {a: 1})", "[]"},
				{"USE " + test.use + " MATCH (n:T) RETURN n.a", "[[1]]"},
				{"CALL { USE " + test.use + " MATCH (n:T) RETURN n.a AS a } RETURN a", "[[1]]"},
				{"CALL { USE " + test.use + " CREATE (:T {a: 2}) } RETURN 1", "[[1]]"},
				{"UNWIND [3, 4] AS i CALL (i) { USE " + test.use + " CREATE (:T {a: i}) } RETURN i", "[[3] [4]]"},
				{"MATCH (n:T) RETURN count(n)", "[[4]]"},
				{"USE nope MATCH (n) RETURN n", "Neo.ClientError.Database.DatabaseNotFound"},
			} {
				if got := run(cs, step.query); got != step.want {
					t.Errorf("%s: %s, want %s", step.query, got, step.want)
				}
			}
			if got := run(open(), "MATCH (n) RETURN count(n)"); got != "[[0]]" {
				t.Errorf("nodes saved before the commit: %s", got)
			}
			test.graph.ReleaseWorkingTxnLocks(cs.txn)
			if got := run(open(), "CALL { USE "+test.use+" CREATE (:T) } RETURN 1"); got != "[[1]]" {
				t.Errorf("auto-commit: %s", got)
			}
			if got := run(open(), "MATCH (n) RETURN count(n)"); got != "[[1]]" {
				t.Errorf("nodes after an auto-commit query: %s", got)
			}
		})
	}
	// Another database keeps its own transaction, and a unit subquery keeps the outer rows.
	if err := manager.Create("other"); err != nil {
		t.Fatal(err)
	}
	server := NewServerWithManagerAndAuth(manager, "test", "neo4j", "password")
	result, err := server.executeQuery(&connState{principal: "neo4j", roles: []string{"admin"}, database: "neo4j"}, "UNWIND [1, 2] AS i CALL (i) { USE other CREATE (:T {a: i}) } RETURN i", cypher.Params{})
	if err != nil || fmt.Sprint(result.Rows) != "[[1] [2]]" {
		t.Errorf("another database: %v %v", result, err)
	}
}
