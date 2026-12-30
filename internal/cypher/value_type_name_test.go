package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The expected names come from Neo4j 5.26 and 2026.11, which agree for both
// Cypher versions.
func TestValueTypeNames(t *testing.T) {
	for value, want := range map[string]string{
		"null":                                   "NULL",
		"1":                                      "INTEGER NOT NULL",
		"time()":                                 "ZONED TIME NOT NULL",
		"localtime()":                            "LOCAL TIME NOT NULL",
		"datetime()":                             "ZONED DATETIME NOT NULL",
		"localdatetime()":                        "LOCAL DATETIME NOT NULL",
		"n":                                      "NODE NOT NULL",
		"[]":                                     "LIST<NOTHING> NOT NULL",
		"[null]":                                 "LIST<NULL> NOT NULL",
		"[1, null]":                              "LIST<INTEGER> NOT NULL",
		"[1, 'a']":                               "LIST<STRING NOT NULL | INTEGER NOT NULL> NOT NULL",
		"[[], [1]]":                              "LIST<LIST<INTEGER NOT NULL> NOT NULL> NOT NULL",
		"[[1], [1, null]]":                       "LIST<LIST<INTEGER> NOT NULL> NOT NULL",
		"[[1], [null]]":                          "LIST<LIST<NULL> NOT NULL | LIST<INTEGER NOT NULL> NOT NULL> NOT NULL",
		"[[1, null], [null]]":                    "LIST<LIST<INTEGER> NOT NULL> NOT NULL",
		"[[1], ['a'], [1, 'a']]":                 "LIST<LIST<STRING NOT NULL | INTEGER NOT NULL> NOT NULL> NOT NULL",
		"[[1, null], [1, 2.5]]":                  "LIST<LIST<INTEGER> NOT NULL | LIST<INTEGER NOT NULL | FLOAT NOT NULL> NOT NULL> NOT NULL",
		"[[1, 2], ['a'], null]":                  "LIST<LIST<STRING NOT NULL> | LIST<INTEGER NOT NULL>> NOT NULL",
		"[[1, 'a', 2.5], [true, 1.5], [date()]]": "LIST<LIST<DATE NOT NULL> NOT NULL | LIST<BOOLEAN NOT NULL | FLOAT NOT NULL> NOT NULL | LIST<STRING NOT NULL | INTEGER NOT NULL | FLOAT NOT NULL> NOT NULL> NOT NULL",
		"[p, r, n, [1], {a: 1}, null, point({x: 1, y: 1}), duration('P1D')]": "LIST<DURATION | POINT | NODE | RELATIONSHIP | MAP | LIST<INTEGER NOT NULL> | PATH> NOT NULL",
	} {
		for _, version := range []string{"CYPHER 5 ", "CYPHER 25 "} {
			result, err := Exec(graph.New(), mustParse(t, version+"CREATE (:S)-[:R]->() WITH 1 AS one MATCH p = (n:S)-[r]->() RETURN valueType("+value+")"))
			if err != nil {
				t.Errorf("%svalueType(%s): %v", version, value, err)
			} else if got := result.Rows[0][0]; got != want {
				t.Errorf("%svalueType(%s) = %v, want %s", version, value, got, want)
			}
		}
	}
}
