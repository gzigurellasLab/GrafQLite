package boltserver

import (
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// User, role and privilege commands take effect together when their transaction commits.
func TestAdministrationCommandsInTransaction(t *testing.T) {
	path := t.TempDir()
	database, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server := NewServerWithAuth(database, "test", "neo4j", "password")
	open := func(name string) *connState {
		cs := &connState{principal: "neo4j", roles: []string{"admin"}, database: name}
		if name == "system" {
			cs.adminTxn = &adminTransaction{}
		} else {
			cs.txn = database.BeginWorking("test")
		}
		return cs
	}
	run := func(cs *connState, query string) error {
		params := cypher.Params{}
		if err := server.authorizeQueryWithParams(cs, query, params); err != nil {
			return err
		}
		_, err := server.executeQuery(cs, query, params)
		return err
	}
	must := func(cs *connState, queries ...string) {
		t.Helper()
		for _, query := range queries {
			if err := run(cs, query); err != nil {
				t.Fatalf("%s: %v", query, err)
			}
		}
	}
	users := func(s *Server) string {
		var names []string
		for _, name := range []string{"ua", "ub"} {
			if user, ok := s.lookupUser(name); ok {
				names = append(names, name+":"+strings.Join(user.Roles, "+"))
			}
		}
		return strings.Join(names, " ")
	}
	const create = "CREATE USER ua SET PASSWORD 'password12' CHANGE NOT REQUIRED"
	for _, name := range []string{"neo4j", "system"} {
		must(open(name), create)
		if got := users(server); got != "" {
			t.Fatalf("%s: users %q are visible before the commit", name, got)
		}
	}
	cs := open("system")
	must(cs, create, "CREATE USER ub SET PASSWORD 'password12'", "GRANT ROLE reader TO ua", "SHOW USERS", "DROP USER ub")
	if err := server.commitAdministration(cs); err != nil {
		t.Fatal(err)
	}
	if got := users(server); got != "ua:reader" {
		t.Fatalf("users after the commit: %q", got)
	}
	if got := users(NewServerWithAuth(database, "test", "neo4j", "password")); got != "ua:reader" {
		t.Fatalf("users after a restart: %q", got)
	}

	// Another session creates the same user first: nothing of the transaction stays.
	cs = open("system")
	must(cs, "DROP USER ua", "CREATE USER ub SET PASSWORD 'password12'")
	must(&connState{principal: "neo4j", roles: []string{"admin"}, database: "system"}, "CREATE USER ub SET PASSWORD 'password12'")
	if err := server.commitAdministration(cs); err == nil {
		t.Fatal("a conflicting commit succeeded")
	}
	if got := users(server); got != "ua:reader ub:" {
		t.Fatalf("users after the failed commit: %q", got)
	}

	const forbidden = "Neo.ClientError.Transaction.ForbiddenDueToTransactionType"
	for _, test := range []struct{ name, first, second, message string }{
		{"neo4j", "RETURN 1", "SHOW USERS", "Administration command after executing Read query"},
		{"neo4j", "CREATE (:T)", "DROP USER ua", "Administration command after executing Write query"},
		{"neo4j", "CREATE INDEX i FOR (n:T) ON (n.a)", "DROP USER ua", "Administration command after executing Schema modification"},
		{"neo4j", "DROP USER ua", "RETURN 1", "Read query after executing Administration command"},
		{"neo4j", "DROP USER ua", "CREATE (:T)", "Write query after executing Administration command"},
		{"neo4j", "DROP USER ua", "CREATE INDEX i FOR (n:T) ON (n.a)", "Schema modification after executing Administration command"},
		{"neo4j", "DROP USER ua", "SHOW INDEXES", "Read query after executing Administration command"},
		{"system", "DROP USER ua", "RETURN 1", "Read query after executing Administration command"},
	} {
		cs := open(test.name)
		must(cs, test.first)
		if err := run(cs, test.second); err == nil || boltErrorCode(err) != forbidden || !strings.Contains(err.Error(), test.message) {
			t.Errorf("%s, then %s: %v", test.first, test.second, err)
		} else if status := gqlstatus.Of(err); status.Code != "25N01" || !strings.Contains(status.Description(), "'"+test.second+"'") {
			t.Errorf("%s, then %s: %+v", test.first, test.second, status)
		}
	}
	if err := run(open("system"), "RETURN 1"); err == nil || boltErrorCode(err) != "Neo.ClientError.Statement.SemanticError" {
		t.Errorf("a graph query on system: %v", err)
	}
	if err := run(open("system"), "CREATE DATABASE other WAIT"); err == nil || !strings.Contains(err.Error(), "single database file") {
		t.Errorf("a database command for a server with one file: %v", err)
	}
	reader := open("neo4j")
	reader.principal, reader.roles = "ua", []string{"reader"}
	if err := run(reader, "DROP USER ub"); err == nil || boltErrorCode(err) != "Neo.ClientError.Security.Forbidden" {
		t.Errorf("a reader drops a user in a transaction: %v", err)
	}
}
