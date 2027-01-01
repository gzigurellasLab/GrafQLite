package boltserver

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// compositeServer has a composite database "films" with the constituents
// "films.old" and "films.new", and a user ann who can read all but "films.new". The
// user bob can read the title of the new films and the year of the old ones.
// The function runs "user> query" in a session on a database, and "user> BEGIN
// query" in a transaction that it rolls back.
func compositeServer(t *testing.T) func(database, query string) string {
	t.Helper()
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { manager.Close() })
	server := NewServerWithManagerUsers(manager, "test", map[string]User{
		"neo4j": {Password: "password", Roles: []string{"admin"}},
		"ann":   {Password: "password", Roles: []string{"reader", "limited"}},
		"eve":   {Password: "password", Roles: []string{"editor"}},
		"bob":   {Password: "password", Roles: []string{"titles"}},
	})
	connect := serveUsers(t, server)
	run := func(user, database, query string) string {
		session := connect(user).NewSession(neo4j.SessionConfig{DatabaseName: database})
		defer session.Close()
		start := session.Run
		command, explicit := strings.CutPrefix(query, "BEGIN ")
		if explicit {
			transaction, err := session.BeginTransaction()
			if err != nil {
				return err.Error()
			}
			defer transaction.Close()
			start = func(query string, params map[string]any, _ ...func(*neo4j.TransactionConfig)) (neo4j.Result, error) {
				return transaction.Run(query, params)
			}
		}
		result, err := start(command, nil)
		if err != nil {
			return err.Error()
		}
		records, err := result.Collect()
		if err != nil {
			return err.Error()
		}
		var rows []string
		for _, record := range records {
			rows = append(rows, strings.Trim(fmt.Sprintln(record.Values...), "\n"))
		}
		return strings.Join(rows, ", ")
	}
	for _, query := range []string{
		"CREATE DATABASE old", "CREATE DATABASE new", "CREATE COMPOSITE DATABASE films",
		"CREATE ALIAS films.old FOR DATABASE old", "CREATE ALIAS films.new FOR DATABASE new",
		"CREATE ROLE limited", "CREATE ROLE titles", "GRANT ACCESS ON DATABASE * TO titles",
		"GRANT MATCH {title} ON GRAPH new TO titles", "GRANT MATCH {year} ON GRAPH old TO titles",
		"DENY ACCESS ON DATABASE new TO limited",
	} {
		if got := run("neo4j", "system", query); got != "" {
			t.Fatalf("%s: %s", query, got)
		}
	}
	run("neo4j", "old", "CREATE (:Movie {title: 'Metropolis', year: 1927})")
	run("neo4j", "new", "CREATE (:Movie {title: 'Dune', year: 2021})")
	return func(database, query string) string {
		user, text, other := strings.Cut(query, "> ")
		if !other {
			user, text = "neo4j", query
		}
		return run(user, database, text)
	}
}
