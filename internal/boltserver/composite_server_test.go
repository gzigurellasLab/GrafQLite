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
// query; query" in a transaction that it commits if there is no error.
func compositeServer(t *testing.T) func(database, query string) string {
	t.Helper()
	_, run := compositeServerWithDrivers(t)
	return run
}

func compositeServerWithDrivers(t *testing.T) (connect func(user string) neo4j.Driver, run func(database, query string) string) {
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
	connect = serveUsers(t, server)
	run = func(database, query string) string {
		user, text := userOf(query)
		session := connect(user).NewSession(neo4j.SessionConfig{DatabaseName: database})
		defer session.Close()
		if commands, explicit := strings.CutPrefix(text, "BEGIN "); explicit {
			transaction, err := session.BeginTransaction()
			if err != nil {
				return err.Error()
			}
			defer transaction.Close()
			var results []string
			for _, command := range strings.Split(commands, "; ") {
				got := rowsText(transaction.Run(command, nil))
				results = append(results, got)
				if strings.Contains(got, "Neo4jError") {
					return strings.Join(results, "; ")
				}
			}
			if err := transaction.Commit(); err != nil {
				results = append(results, err.Error())
			}
			return strings.Join(results, "; ")
		}
		return rowsText(session.Run(text, nil))
	}
	for _, query := range []string{
		"CREATE DATABASE old", "CREATE DATABASE new", "CREATE COMPOSITE DATABASE films",
		"CREATE ALIAS films.old FOR DATABASE old", "CREATE ALIAS films.new FOR DATABASE new",
		"CREATE ROLE limited", "CREATE ROLE titles", "GRANT ACCESS ON DATABASE * TO titles",
		"GRANT MATCH {title} ON GRAPH new TO titles", "GRANT MATCH {year} ON GRAPH old TO titles",
		"DENY ACCESS ON DATABASE new TO limited",
	} {
		if got := run("system", query); got != "" {
			t.Fatalf("%s: %s", query, got)
		}
	}
	run("old", "CREATE (:Movie {title: 'Metropolis', year: 1927})")
	run("new", "CREATE (:Movie {title: 'Dune', year: 2021})")
	return connect, run
}

// userOf splits "user> query".
func userOf(text string) (user, query string) {
	if user, query, other := strings.Cut(text, "> "); other && !strings.Contains(user, " ") {
		return user, query
	}
	return "neo4j", text
}

func rowsText(result neo4j.Result, err error) string {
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
