package boltserver

import (
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

func TestDroppingTheDefaultDatabase(t *testing.T) {
	root := t.TempDir()
	open := func() (*db.Manager, func(database, query string) string) {
		manager, err := db.OpenManager(root)
		if err != nil {
			t.Fatal(err)
		}
		server := NewServerWithManagerUsers(manager, "test", map[string]User{"neo4j": {Password: "password", Roles: []string{"admin"}}})
		return manager, func(database, query string) string {
			cs := &connState{principal: "neo4j", roles: []string{"admin"}, database: database, connectionID: "bolt-1"}
			result, err := server.executeQuery(cs, query, cypher.Params{})
			return catalogText(result, err)
		}
	}
	expect := func(what, got, want string) {
		t.Helper()
		if want == "" && got != "" || !strings.Contains(got, want) {
			t.Errorf("%s: %s; want %q", what, got, want)
		}
	}
	manager, run := open()
	run("neo4j", "CREATE (:A)")
	run("system", "CREATE DATABASE other WAIT")
	expect("drop", run("system", "DROP DATABASE neo4j WAIT"), "caught up")
	onSystem := func() {
		t.Helper()
		expect("databases", run("system", "SHOW DATABASES YIELD name ORDER BY name"), "other, system")
		expect("default database", run("system", "SHOW DEFAULT DATABASE YIELD name"), "")
		expect("users", run("system", "SHOW USERS YIELD user RETURN count(*)"), "1")
		expect("roles", run("system", "SHOW ROLES YIELD role WHERE role = 'admin' RETURN role"), "admin")
		expect("privileges", run("system", "SHOW PRIVILEGES YIELD role RETURN count(*) > 1"), "true")
		expect("current user", run("system", "SHOW CURRENT USER YIELD user"), "neo4j")
		expect("transactions", run("system", "SHOW TRANSACTIONS YIELD username"), "")
		expect("procedures", run("system", "SHOW PROCEDURES YIELD name WHERE name = 'dbms.info' RETURN name"), "dbms.info")
		expect("settings", run("system", "SHOW SETTINGS YIELD name RETURN count(*) > 1"), "true")
		expect("call", run("system", "CALL dbms.components() YIELD name RETURN count(*)"), "1")
		expect("query", run("neo4j", "RETURN 1"), "neo4j")
		expect("other database", run("other", "RETURN 1"), "1")
	}
	onSystem()
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	manager, run = open()
	onSystem()
	expect("create", run("system", "CREATE DATABASE neo4j WAIT"), "caught up")
	expect("new database", run("neo4j", "MATCH (n) RETURN count(n)"), "0")
	expect("default database", run("system", "SHOW DEFAULT DATABASE YIELD name"), "neo4j")
	run("neo4j", "CREATE (:A)")
	expect("replace", run("system", "CREATE OR REPLACE DATABASE neo4j WAIT"), "caught up")
	expect("replaced database", run("neo4j", "MATCH (n) RETURN count(n)"), "0")
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	manager, run = open()
	defer manager.Close()
	expect("reopened", run("system", "SHOW DEFAULT DATABASE YIELD name"), "neo4j")
}
