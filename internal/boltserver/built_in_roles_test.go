package boltserver

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

func roleServer(t *testing.T) (*Server, func(string) []string) {
	t.Helper()
	database, err := db.Open(filepath.Join(t.TempDir(), "roles"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	server := NewServerWithUsers(database, "test", map[string]User{
		"neo4j": {Password: "password", Roles: []string{"admin"}},
		"ann":   {Password: "password", Roles: []string{"reader"}},
		"bob":   {Password: "password", Roles: []string{"editor"}},
	})
	connect := serveUsers(t, server)
	return server, func(query string) []string {
		t.Helper()
		user, text, other := strings.Cut(query, "> ")
		if !other {
			user, text = "neo4j", query
		}
		var rows []string
		for _, record := range runQuery(t, connect(user), text, nil) {
			rows = append(rows, strings.Trim(fmt.Sprintln(record.Values...), "\n"))
		}
		return rows
	}
}

const readerCommands = "[GRANT ACCESS ON DATABASE * TO `reader` GRANT MATCH {*} ON GRAPH * NODE * TO `reader` " +
	"GRANT MATCH {*} ON GRAPH * RELATIONSHIP * TO `reader` GRANT SHOW CONSTRAINT ON DATABASE * TO `reader` GRANT SHOW INDEX ON DATABASE * TO `reader`]"

func TestBuiltInRoleCanBeRecreated(t *testing.T) {
	server, run := roleServer(t)
	run("CREATE (:Person {name: 'Ann'})")
	names := "MATCH (p:Person) RETURN p.name"
	if got := fmt.Sprint(run("SHOW ROLE reader PRIVILEGES AS COMMANDS")); got != readerCommands {
		t.Errorf("privileges: %s", got)
	}
	if got := fmt.Sprint(run("ann> " + names)); got != "[Ann]" {
		t.Errorf("before: %s", got)
	}
	run("DROP ROLE reader")
	if got := run("SHOW ROLES YIELD role WHERE role = 'reader'"); len(got) != 0 {
		t.Errorf("dropped role is shown: %s", got)
	}
	if got := fmt.Sprint(run("SHOW USERS YIELD user, roles WHERE user = 'ann'")); got != "[ann [PUBLIC]]" {
		t.Errorf("user with a dropped role: %s", got)
	}
	if got := run("ann> " + names); len(got) != 0 {
		t.Errorf("without the role: %s", got)
	}
	runForError(t, serveUsers(t, server)("neo4j"), "", "GRANT ROLE reader TO ann")

	run("CREATE ROLE reader")
	run("GRANT ROLE reader TO ann")
	if got := run("ann> " + names); len(got) != 0 {
		t.Errorf("a new role without privileges: %s", got)
	}
	for _, command := range []string{
		"GRANT ACCESS ON DATABASE * TO reader", "GRANT MATCH {*} ON GRAPH * TO reader",
		"GRANT SHOW CONSTRAINT ON DATABASE * TO reader", "GRANT SHOW INDEX ON DATABASE * TO reader",
	} {
		run(command)
	}
	if got := fmt.Sprint(run("SHOW ROLE reader PRIVILEGES AS COMMANDS")); got != readerCommands {
		t.Errorf("privileges of the new role: %s", got)
	}
	if got := fmt.Sprint(run("ann> " + names)); got != "[Ann]" {
		t.Errorf("after: %s", got)
	}
	runForError(t, serveUsers(t, server)("ann"), "", "CREATE (:Person)")

	reopened := NewServerWithUsers(server.db, "test", nil)
	if got, want := len(reopened.privilegesOf("reader")), 5; got != want {
		t.Errorf("%d privileges after the next start, want %d", got, want)
	}
}

func TestPrivilegesOfBuiltInRoleCanBeRevoked(t *testing.T) {
	server, run := roleServer(t)
	run("CREATE (:Person {name: 'Ann'})")
	run("bob> MATCH (p:Person) SET p.name = 'Bob'")
	run("REVOKE WRITE ON GRAPH * FROM editor")
	runForError(t, serveUsers(t, server)("bob"), "", "MATCH (p:Person) SET p.name = 'Eve'")
	if got := fmt.Sprint(run("bob> MATCH (p:Person) RETURN p.name")); got != "[Bob]" {
		t.Errorf("read: %s", got)
	}
	run("CREATE ROLE copy AS COPY OF editor")
	if got := fmt.Sprint(run("SHOW ROLE copy PRIVILEGES YIELD action RETURN collect(DISTINCT action)")); strings.Contains(got, "write") {
		t.Errorf("copy: %s", got)
	}
	run("REVOKE MATCH {*} ON GRAPH * FROM reader")
	if got := run("ann> MATCH (p:Person) RETURN p.name"); len(got) != 0 {
		t.Errorf("without the privilege: %s", got)
	}
}

func TestAdminRoleCanBeReplaced(t *testing.T) {
	server, run := roleServer(t)
	run("CREATE ROLE admin2 AS COPY OF admin")
	run("GRANT ROLE admin2 TO neo4j")
	run("DROP ROLE admin")
	run("CREATE USER eve SET PASSWORD 'password' CHANGE NOT REQUIRED")
	run("RENAME ROLE admin2 TO admin")
	run("CREATE (:Person {name: 'Ann'})")
	run("CREATE INDEX FOR (p:Person) ON (p.name)")
	run("SHOW SETTINGS")
	run("CREATE ROLE reader IF NOT EXISTS")
	run("CREATE OR REPLACE ROLE reader")
	if got := fmt.Sprint(run("SHOW USERS YIELD user, roles WHERE user IN ['neo4j', 'ann'] RETURN user, roles ORDER BY user")); got != "[ann [PUBLIC] neo4j [admin PUBLIC]]" {
		t.Errorf("roles: %s", got)
	}
	if got := fmt.Sprint(run("SHOW ROLES YIELD role, immutable WHERE immutable RETURN role")); got != "[]" {
		t.Errorf("immutable roles: %s", got)
	}

	// The user of the command line is an administrator, also without the role.
	run("DROP ROLE admin")
	runForError(t, serveUsers(t, server)("neo4j"), "", "CREATE ROLE other")
	restarted := NewServerWithUsers(server.db, "test", map[string]User{"neo4j": {Password: "password", Roles: []string{"admin"}}})
	runQuery(t, serveUsers(t, restarted)("neo4j"), "CREATE ROLE other", nil)
}

// Neo4j has no role writer, and so a query may create it.
func TestWriterRoleCanBeCreated(t *testing.T) {
	_, run := roleServer(t)
	run("CREATE ROLE writer")
	if got := run("SHOW ROLE writer PRIVILEGES"); len(got) != 0 {
		t.Errorf("privileges: %s", got)
	}
}

func TestDroppedRoleIsTakenFromUsersAndRules(t *testing.T) {
	_, run := roleServer(t)
	run("CREATE ROLE analyst")
	run("GRANT ROLE analyst TO ann, bob")
	run("CYPHER 25 CREATE AUTH RULE rule SET CONDITION true SET ENABLED true")
	run("CYPHER 25 GRANT ROLE analyst TO AUTH RULE rule")
	run("DROP ROLE analyst")
	run("CREATE ROLE analyst")
	if got := fmt.Sprint(run("SHOW ROLES WITH USERS YIELD role, member WHERE role = 'analyst' RETURN member")); got != "[<nil>]" {
		t.Errorf("members: %s", got)
	}
}
