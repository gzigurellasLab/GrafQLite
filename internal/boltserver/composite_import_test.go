package boltserver

import (
	"strings"
	"testing"
)

// USE can follow a WITH that imports variables.
func TestUseAfterImportingWith(t *testing.T) {
	run := compositeServer(t)
	for _, test := range [][2]string{
		{"UNWIND [1] AS x CALL { WITH x USE films.new MATCH (y) RETURN y.title AS n } RETURN n", "Dune"},
		{"UNWIND [1, 2] AS x CALL { WITH x USE films.new MATCH (y) WITH x, count(y) AS c RETURN c + x AS n } RETURN n", "2, 3"},
		{"UNWIND [1] AS x CALL { WITH * USE films.old MATCH (y) RETURN y.title AS n } RETURN n", "Metropolis"},
		{"UNWIND ['films.new', 'films.old'] AS x CALL { WITH x USE graph.byName(x) MATCH (y) RETURN y.title AS n } RETURN n", "Dune, Metropolis"},
		{"UNWIND [1] AS x CALL { WITH x USE films.new WITH x AS z MATCH (y) WHERE z = 1 RETURN y.title AS n } RETURN n", "Dune"},
		{"UNWIND [1] AS x CALL { WITH x USE films.new MATCH (y) RETURN y.title AS n UNION WITH x USE films.old MATCH (y) RETURN y.title AS n } RETURN n", "Dune, Metropolis"},
		{"UNWIND [1] AS x RETURN COUNT { WITH x USE films.new MATCH (y) RETURN y } AS n", "1"},
		{"UNWIND [1] AS x RETURN EXISTS { WITH x USE films.new MATCH (y {title: 'Dune'}) RETURN y } AS n", "true"},
		{"UNWIND [1] AS x RETURN COLLECT { WITH x USE films.old MATCH (y) RETURN y.title } AS n", "[Metropolis]"},
	} {
		if got := run("films", test[0]); got != test[1] {
			t.Errorf("%s: %s, want %s", test[0], got, test[1])
		}
	}
	const either = "USE clause must be either the first clause in a (sub-)query or preceded by an importing WITH clause in a sub-query."
	for _, test := range [][2]string{
		{"WITH 1 AS x USE films.new RETURN x", either},
		{"UNWIND [1] AS x CALL { WITH 1 AS y USE films.new RETURN 1 AS n } RETURN n", either},
		{"UNWIND [1] AS x CALL { WITH x AS y USE films.new RETURN 1 AS n } RETURN n", either},
		{"UNWIND [1] AS x CALL { WITH x LIMIT 1 USE films.new RETURN 1 AS n } RETURN n", either},
		{"UNWIND [1] AS x CALL { WITH x WITH x USE films.new RETURN 1 AS n } RETURN n", either},
		{"UNWIND [1] AS x RETURN COUNT { WITH x AS y USE films.new RETURN 1 AS n } AS n", either},
		{"UNWIND [1] AS x CALL (x) { WITH x USE films.new RETURN 1 AS n } RETURN n", "USE clause must be the first clause in a (sub-)query."},
	} {
		if got := run("films", test[0]); !strings.HasPrefix(got, "Neo4jError: Neo.ClientError.Statement.SyntaxError ("+test[1]) {
			t.Errorf("%s: %s, want %s", test[0], got, test[1])
		}
	}
}
