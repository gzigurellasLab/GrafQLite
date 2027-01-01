package boltserver

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// The database of a single file has the default name of Neo4j. Version 0.1
// called it "gql", and clients, users and privileges can still use that name.
func TestNamesOfTheDefaultDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "graph.gqlite")
	state := `{"users": {}, "rolePrivileges": {"hidden": [{"effect": "DENY", "action": "MATCH", "scope": "GRAPH",
		"graph": "gql", "entityKind": "NODE", "elements": ["Secret"], "properties": ["*"]}]}}`
	if err := os.WriteFile(path+".auth.json", []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	server := NewServerWithUsers(d, "test", map[string]User{
		"neo4j": {Password: "password", Roles: []string{"admin"}, HomeDatabase: "gql"},
		"alice": {Password: "password", Roles: []string{"reader", "hidden"}},
	})
	connect := serveUsers(t, server)

	run := func(user, database, query string) (string, error) {
		rows, err := collectRows(connect(user), database, query)
		return strings.Join(rows, ";"), err
	}
	if _, err := run("neo4j", "", "CREATE (:Secret)"); err != nil {
		t.Fatal(err)
	}
	for _, database := range []string{"", "neo4j", "NEO4J", "gql"} {
		for query, want := range map[string]string{
			"SHOW HOME DATABASE YIELD name":              "[neo4j]",
			"CALL db.info() YIELD name":                  "[neo4j]",
			"USE neo4j RETURN 1":                         "[1]",
			"USE gql RETURN 1":                           "[1]",
			"CALL () { USE gql RETURN 2 AS x } RETURN x": "[2]",
		} {
			if got, err := run("neo4j", database, query); err != nil || got != want {
				t.Errorf("database %q, %s: %q, %v; want %q", database, query, got, err, want)
			}
		}
		if got, err := run("alice", database, "MATCH (n) RETURN count(n)"); err != nil || got != "[0]" {
			t.Errorf("database %q: alice counts %q nodes, %v", database, got, err)
		}
	}
	if _, err := run("neo4j", "other", "RETURN 1"); err == nil {
		t.Error("the database other does not exist")
	}
}

func collectRows(driver neo4j.Driver, database, query string) ([]string, error) {
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: database})
	defer session.Close()
	result, err := session.Run(query, nil)
	if err != nil {
		return nil, err
	}
	var rows []string
	for result.Next() {
		rows = append(rows, fmt.Sprint(result.Record().Values))
	}
	return rows, result.Err()
}
