package boltserver

import (
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

func TestUserCommandsAfterQueryOptions(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	server := NewServerWithAuth(database, "graphdb 1.0", "neo4j", "password")
	admin := &connState{principal: "neo4j", roles: []string{"admin"}, database: "system"}
	for _, test := range []struct{ query, err string }{
		{"CYPHER 25 CREATE USER ada SET PASSWORD 'password1'", ""},
		{"CYPHER 5 CREATE USER bob SET PASSWORD 'password1'", ""},
		{"CYPHER ALTER USER ada SET PASSWORD CHANGE NOT REQUIRED", ""},
		{"CYPHER runtime = slotted RENAME USER ada TO eve", ""},
		{"CYPHER 25 GRANT ROLE reader TO eve", ""},
		{"CYPHER planner=cost SHOW USERS", ""},
		{"CYPHER foo=bar DROP USER eve", "Unsupported options: foo"},
		{"CYPHER 25 DROP USER eve", ""},
		{"CYPHER 5 CYPHER 5 DROP USER bob", ""},
		{"CYPHER 25 TERMINATE TRANSACTIONS 'x'", ""},
	} {
		if err := server.authorizeQuery(admin, test.query); err != nil {
			t.Errorf("%s: not authorized: %v", test.query, err)
		}
		_, handled, err := server.executeAdminQueryFor(admin, test.query)
		if !handled || (err == nil) != (test.err == "") || err != nil && !strings.Contains(err.Error(), test.err) {
			t.Errorf("%s: handled %v, %v; want %q", test.query, handled, err, test.err)
		}
	}
	if len(server.users) != 1 {
		t.Errorf("got %d users, want only neo4j", len(server.users))
	}
}

func TestQueryOptionsDoNotAvoidPrivileges(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	server := NewServerWithAuth(database, "graphdb 1.0", "neo4j", "password")
	admin := &connState{principal: "neo4j", roles: []string{"admin"}, database: "system"}
	if _, _, err := server.executeAdminQueryFor(admin, "CREATE USER ada SET PASSWORD 'password1' CHANGE NOT REQUIRED"); err != nil {
		t.Fatal(err)
	}
	ada := &connState{principal: "ada", database: "system"}
	for _, prefix := range []string{"", "CYPHER ", "CYPHER 25 ", "CYPHER planner = cost ", "CYPHER 5 CYPHER 5 ", "PROFILE CYPHER 25 "} {
		for _, command := range []string{"DROP USER neo4j", "CREATE USER x SET PASSWORD 'password1'", "SHOW USERS"} {
			if err := server.authorizeQuery(ada, prefix+command); err == nil {
				t.Errorf("%s%s: authorized", prefix, command)
			}
		}
	}
}
