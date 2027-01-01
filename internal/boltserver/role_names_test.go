package boltserver

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

func TestRoleNamesAreCaseSensitive(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	connect := serveUsers(t, NewServerWithAuth(database, "test", "neo4j", "password"))
	admin := connect("neo4j")
	for _, query := range []string{
		"CREATE (:Person {name: 'Ann', salary: 10})",
		"CREATE ROLE Analyst",
		"CREATE ROLE analyst",
		"CREATE ROLE ADMIN",
		"CREATE ROLE Other IF NOT EXISTS AS COPY OF Analyst",
		"GRANT READ {*} ON GRAPH * NODES Person TO Analyst",
		"GRANT TRAVERSE ON GRAPH * NODES Person TO Analyst, analyst",
		"GRANT ACCESS ON DATABASE * TO Analyst, analyst",
		"CREATE USER ann SET PASSWORD 'password' CHANGE NOT REQUIRED",
		"CREATE USER bob SET PASSWORD 'password' CHANGE NOT REQUIRED",
		"GRANT ROLE Analyst TO ann",
		"GRANT ROLE analyst, ADMIN TO bob",
		"DROP ROLE ANALYST IF EXISTS",
		"RENAME ROLE Other TO other",
	} {
		runQuery(t, admin, query, nil)
	}
	table := func(query string) string {
		var rows []string
		for _, record := range runQuery(t, admin, query, nil) {
			rows = append(rows, fmt.Sprint(record.Values...))
		}
		return strings.Join(rows, ",")
	}
	if got, want := table("SHOW ROLES YIELD role WHERE toLower(role) IN ['analyst', 'admin', 'other'] RETURN role ORDER BY role"), "ADMIN,Analyst,admin,analyst,other"; got != want {
		t.Errorf("roles: %s, want %s", got, want)
	}
	if got, want := table("SHOW ROLE Analyst PRIVILEGES YIELD role RETURN DISTINCT role"), "Analyst"; got != want {
		t.Errorf("roles with privileges: %s, want %s", got, want)
	}
	salary := "MATCH (p:Person) RETURN p.salary"
	if records := runQuery(t, connect("ann"), salary, nil); len(records) != 1 || records[0].Values[0] != int64(10) {
		t.Errorf("Analyst reads %v", records)
	}
	if records := runQuery(t, connect("bob"), salary, nil); len(records) != 1 || records[0].Values[0] != nil {
		t.Errorf("analyst reads %v", records)
	}
	runForError(t, connect("bob"), "", "CREATE USER eve SET PASSWORD 'password'")
	runForError(t, admin, "", "GRANT ROLE ANALYST TO ann")
}

// Version 0.1 stored the names of roles in lower case.
func TestRolesOfEarlierVersions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auth.json")
	stored := `{"users": {"ann": {"Roles": ["analyst"]}},
		"rolePrivileges": {"analyst": [], "public": []},
		"authRules": {"rule": {"condition": "true", "roles": ["Analyst", "Reader"]}}}`
	if err := os.WriteFile(path, []byte(stored), 0o600); err != nil {
		t.Fatal(err)
	}
	server := &Server{usersPath: path}
	server.loadUsers()
	if got := fmt.Sprint(server.users["ann"].Roles, server.authRules["rule"].Roles); got != "[analyst] [analyst reader]" {
		t.Errorf("roles: %s", got)
	}
}
