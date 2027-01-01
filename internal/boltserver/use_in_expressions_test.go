package boltserver

import (
	"strings"
	"testing"
)

// The USE of a subquery in an expression, and of a branch of WHEN, selects the
// graph as it does in CALL.
func TestUseInExpressionsAndBranches(t *testing.T) {
	run := compositeServer(t)
	for _, test := range []struct{ query, want string }{
		{"RETURN COLLECT { USE new MATCH (m:Movie) RETURN m.title } AS t", "[Dune]"},
		{"RETURN COLLECT { USE old MATCH (m:Movie) RETURN m.title } AS t", "[Metropolis]"},
		{"WITH 'x' AS x RETURN COLLECT { USE new MATCH (m:Movie) RETURN x } AS t", "[x]"},
		{"WITH 'Dune' AS x RETURN COLLECT { USE new MATCH (m:Movie {title: x}) RETURN m.title AS x } AS t", "[Dune]"},
		{"RETURN EXISTS { USE new MATCH (m:Movie {title: 'Dune'}) } AS t", "true"},
		{"RETURN EXISTS { USE new MATCH (m:Movie {title: 'Metropolis'}) RETURN m } AS t", "false"},
		{"RETURN COUNT { USE new MATCH (m:Movie {title: 'Dune'}) } AS t", "1"},
		{"RETURN COUNT { USE new MATCH (m:Movie {title: 'Dune'}) UNWIND [1, 2] AS i RETURN i } AS t", "2"},
		{"RETURN COUNT { USE new MATCH (m:Movie {title: 'Metropolis'}) } AS t", "0"},
		{"RETURN COLLECT { RETURN 'x' AS t UNION USE new MATCH (m:Movie) RETURN m.title AS t } AS t", "[x Dune]"},
		{"CYPHER 25 WHEN true THEN USE new MATCH (m:Movie) RETURN m.title AS t", "Dune"},
		{"CYPHER 25 WHEN true THEN USE old MATCH (m:Movie) RETURN m.title AS t", "Metropolis"},
		{"CYPHER 25 WHEN false THEN RETURN 1 AS t ELSE USE new MATCH (m:Movie) RETURN m.title AS t", "Dune"},
		{"CYPHER 25 LET t = 'x' CALL (t) { WHEN true THEN USE new MATCH (m:Movie) RETURN m.title + t AS u } RETURN u AS t", "Dunex"},
		{"ann> RETURN EXISTS { USE old MATCH (m:Movie) } AS t", "true"},
		{"bob> RETURN COLLECT { USE new MATCH (m:Movie) RETURN m.title } AS t", "[Dune]"},
		{"bob> RETURN COLLECT { USE new MATCH (m:Movie) RETURN m.year } AS t", "[<nil>]"},
	} {
		if got := run("old", test.query); got != test.want {
			t.Errorf("%s: %s; want %s", test.query, got, test.want)
		}
	}
	for _, query := range []string{
		"RETURN EXISTS { USE new MATCH (m:Movie) } AS t",
		"RETURN COLLECT { USE films.new MATCH (m:Movie) RETURN m.title } AS t",
		"CYPHER 25 WHEN true THEN USE new MATCH (m:Movie) RETURN m.title AS t",
	} {
		if got := run("old", "ann> "+query); !strings.Contains(got, "Security.Forbidden (ACCESS on database") {
			t.Errorf("%s: %s", query, got)
		}
	}
	if got := run("old", "RETURN EXISTS { USE nowhere MATCH (m) } AS t"); !strings.Contains(got, "DatabaseNotFound") {
		t.Error(got)
	}
}
