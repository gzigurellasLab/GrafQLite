package boltserver

import (
	"errors"
	"strings"
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// describedError is what a driver knows about an error.
func describedError(err error) string {
	var failure *neo4j.Neo4jError
	if !errors.As(err, &failure) {
		return "no error of a server"
	}
	parts := []string{failure.Code}
	for ; failure != nil; failure = failure.GqlCause {
		parts = append(parts, failure.GqlStatus, failure.GqlStatusDescription, string(failure.GqlClassification), failure.Msg)
	}
	return strings.Join(parts, "\n")
}

// An error on another server reaches the client as that server described it.
func TestErrorsOfRemoteDatabases(t *testing.T) {
	connect, run := compositeServerWithDrivers(t)
	driver := connect("neo4j")
	for _, name := range []string{"far", "films.far"} {
		if got := run("system", `CREATE ALIAS `+name+` FOR DATABASE old AT 'bolt://`+driver.Target().Host+`' USER neo4j PASSWORD 'password' DRIVER {ssl_enforced: false}`); got != "" {
			t.Fatal(got)
		}
	}
	if got := run("old", "CREATE CONSTRAINT titles FOR (m:Movie) REQUIRE m.title IS UNIQUE"); got != "" {
		t.Fatal(got)
	}
	failure := func(database, query string, explicit bool) string {
		session := driver.NewSession(neo4j.SessionConfig{DatabaseName: database})
		defer func() { _ = session.Close() }()
		if !explicit {
			result, err := session.Run(query, nil)
			if err == nil {
				_, err = result.Consume()
			}
			return describedError(err)
		}
		tx, err := session.BeginTransaction()
		if err != nil {
			return describedError(err)
		}
		defer func() { _ = tx.Close() }()
		result, err := tx.Run(query, nil)
		if err == nil {
			_, err = result.Consume()
		}
		return describedError(err)
	}
	for _, test := range []struct{ query, code string }{
		{"MATCH (m:Movie) RETURN m.year / 0 AS x", "Neo.ClientError.Statement.ArithmeticError"},
		{"MATCH (m:Movie) RETURN m.title - 1 AS x", "Neo.ClientError.Statement.TypeError"},
		{"MATCH (m:Movie) RETURN toInteger([m.title]) AS x", "Neo.ClientError.Statement.TypeError"},
		{"MATCH (m:Movie) CREATE (:Movie {title: m.title}) RETURN 1 AS x", "Neo.ClientError.Schema.ConstraintValidationFailed"},
		{"MATCH p = shortestPath((m:Movie)-[*]->(m)) RETURN 1 AS x", "Neo.DatabaseError.Statement.ExecutionFailed"},
	} {
		want := failure("old", test.query, false)
		if !strings.HasPrefix(want, test.code+"\n") {
			t.Errorf("%s: %s", test.query, want)
			continue
		}
		for _, explicit := range []bool{false, true} {
			if got := failure("far", test.query, explicit); got != want {
				t.Errorf("%s, explicit %t:\n%s\nwant\n%s", test.query, explicit, got, want)
			}
			if got := failure("films", "CALL () { USE films.far "+test.query+" } RETURN x", explicit); got != want {
				t.Errorf("%s in a composite database, explicit %t:\n%s\nwant\n%s", test.query, explicit, got, want)
			}
		}
	}
}

// Nodes, relationships and paths stay on their server. Their values do not.
func TestElementsAreNotSentToOtherServers(t *testing.T) {
	connect, run := compositeServerWithDrivers(t)
	if got := run("system", `CREATE ALIAS films.far FOR DATABASE old AT 'bolt://`+connect("neo4j").Target().Host+`' USER neo4j PASSWORD 'password' DRIVER {ssl_enforced: false}`); got != "" {
		t.Fatal(got)
	}
	for _, value := range []string{"m", "[1, m]", "{movie: m}", "p"} {
		for _, graph := range []string{"films.new", "films.far"} {
			got := run("films", "CALL () { USE "+graph+" MATCH p = (m:Movie) RETURN "+value+" AS v } CALL (v) { USE films.far RETURN v IS NULL AS x } RETURN x")
			want := "Neo4jError: Neo.ClientError.Statement.TypeError (The variable `v` contains a node, a relationship or a path, which cannot be sent to another server. Pass the values that the query needs, for example properties.)"
			if got != want {
				t.Errorf("%s of %s: %s", value, graph, got)
			}
		}
	}
	if got := run("films", "CALL () { USE films.far MATCH (m:Movie) RETURN m, elementId(m) AS id } CALL (id) { USE films.far MATCH (n) WHERE elementId(n) = id RETURN n.title AS title } RETURN title, m.title"); got != "Metropolis Metropolis" {
		t.Error(got)
	}
}
