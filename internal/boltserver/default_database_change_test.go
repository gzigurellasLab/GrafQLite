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

// The manual: the default database may be an alias or not exist yet, and the
// previous one keeps running.
func TestChangingTheDefaultDatabase(t *testing.T) {
	root := t.TempDir()
	users := map[string]User{"neo4j": {Password: "password", Roles: []string{"admin"}}, "ann": {Password: "password"}}
	open := func() (*db.Manager, func(user, database, query string) string) {
		manager, err := db.OpenManager(root)
		if err != nil {
			t.Fatal(err)
		}
		server := NewServerWithManagerUsers(manager, "test", users)
		return manager, func(user, database, query string) string {
			cs := &connState{principal: user, database: database, connectionID: "bolt-1"}
			if user == "neo4j" {
				cs.roles = []string{"admin"}
			}
			if database == "" {
				cs.database = server.homeDatabase(cs)
			}
			if err := server.authorizeQuery(cs, query); err != nil {
				return err.Error()
			}
			result, err := server.executeQuery(cs, query, cypher.Params{})
			return catalogText(result, err)
		}
	}
	manager, run := open()
	check := func(user, database, query, want string) {
		t.Helper()
		if got := run(user, database, query); got != want {
			t.Errorf("%s on %q: %s\n got %s\nwant %s", user, database, query, got, want)
		}
	}
	const defaults = "SHOW DATABASES YIELD name, default, currentStatus WHERE default RETURN name, currentStatus"
	run("neo4j", "system", "CREATE DATABASE films WAIT")
	run("neo4j", "system", "CREATE ALIAS movies FOR DATABASE films")
	run("neo4j", "system", "CREATE COMPOSITE DATABASE all")
	run("neo4j", "films", "CREATE (:Film)")

	check("neo4j", "system", "CALL dbms.setDefaultDatabase('movies')", "Default database changed to movies")
	check("neo4j", "system", "SHOW DATABASE neo4j YIELD currentStatus", "online")
	for range 2 {
		check("neo4j", "system", defaults, "films online")
		check("neo4j", "", "MATCH (n) RETURN count(n)", "1")
		check("ann", "", "RETURN 1", "1")
		check("ann", "neo4j", "RETURN 1", "ACCESS on database 'neo4j' is not allowed for user 'ann' with roles [PUBLIC].")
		if err := manager.Close(); err != nil {
			t.Fatal(err)
		}
		manager, run = open()
	}
	check("neo4j", "system", "CALL dbms.setDefaultDatabase('later')", "Default database changed to later")
	for range 2 {
		check("neo4j", "system", defaults, "")
		check("neo4j", "", "RETURN 1", "Graph not found: later")
		if err := manager.Close(); err != nil {
			t.Fatal(err)
		}
		manager, run = open()
	}
	run("neo4j", "system", "CREATE DATABASE later WAIT")
	check("neo4j", "system", defaults, "later online")
	check("ann", "", "RETURN 1", "1")
	check("neo4j", "system", "CALL dbms.setDefaultDatabase('system')", "The system database cannot be the default database.")
	check("neo4j", "system", "CALL dbms.setDefaultDatabase('all')", "The composite database 'all' cannot be the default database.")
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
}
