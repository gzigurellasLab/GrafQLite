package cypher

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The values were observed on Neo4j 5.26 and 2026.11.
func TestOuterVariablesStayAfterWithInSubqueries(t *testing.T) {
	for query, want := range map[string]string{
		"UNWIND [1] AS n RETURN EXISTS { UNWIND [2] AS m WITH m WHERE m > n RETURN n } AS z":                                                "[[true]]",
		"UNWIND [1] AS n RETURN COUNT { UNWIND [1,2] AS m WITH m WHERE m > n RETURN n } AS z":                                               "[[1]]",
		"UNWIND [1] AS n RETURN COLLECT { WITH 2 AS m RETURN n + m } AS z":                                                                  "[[[3]]]",
		"UNWIND [1] AS n RETURN COLLECT { UNWIND [1,2] AS m WITH m WITH m + n AS k WITH k + n AS j RETURN j + n } AS z":                     "[[[4 5]]]",
		"UNWIND [1] AS n RETURN COLLECT { UNWIND [1,2] AS m WITH sum(m) AS s RETURN n + s } AS z":                                           "[[[4]]]",
		"UNWIND [1] AS n RETURN COLLECT { UNWIND [1,2] AS m WITH DISTINCT m ORDER BY m DESC LIMIT 1 RETURN n + m } AS z":                    "[[[3]]]",
		"UNWIND [1] AS n RETURN COLLECT { WITH 2 AS m RETURN n + m AS q UNION WITH 3 AS m RETURN n + m AS q } AS z":                         "[[[3 4]]]",
		"UNWIND [1] AS n RETURN COLLECT { WITH 5 AS z RETURN COUNT { WITH 6 AS y RETURN n } + z } AS e":                                     "[[[6]]]",
		"UNWIND [1] AS n RETURN COLLECT { CALL (n) { WITH 1 AS o RETURN n + o AS z } WITH z RETURN z + n } AS e":                            "[[[3]]]",
		"UNWIND [1] AS n CALL (*) { WITH 2 AS m RETURN n + m AS z } RETURN z":                                                               "[[3]]",
		"UNWIND [1] AS n CALL (*) { WITH 2 AS m RETURN n + m AS q UNION WITH 3 AS m RETURN n + m AS q } RETURN q":                           "[[3] [4]]",
		"UNWIND [1] AS n CALL (n) { UNWIND [] AS m WITH count(m) AS c RETURN n + c AS z } RETURN z":                                         "[[1]]",
		"UNWIND [1,2] AS n RETURN n ORDER BY COUNT { UNWIND range(1, 3 - n) AS m WITH m RETURN n }":                                         "[[2] [1]]",
		"UNWIND [1,2] AS n WITH n WHERE EXISTS { UNWIND [2] AS m WITH m WHERE m = n RETURN m } RETURN n":                                    "[[2]]",
		"CREATE (:A)-[:R]->(:B) WITH 1 AS o MATCH (n) RETURN sum(COUNT { WITH 1 AS m MATCH (n)-->(b) RETURN b }) AS z":                      "[[1]]",
		"CREATE (:A {k: 1})-[:R]->(:B) WITH 1 AS o MATCH (n:A) RETURN COLLECT { MATCH (n)-->(b) WITH b RETURN n.k + size(labels(b)) } AS z": "[[[2]]]",
		// next to aggregates
		"UNWIND [1] AS n CALL (n) { UNWIND [1,2] AS m RETURN count(m) + n AS z } RETURN z":                     "[[3]]",
		"UNWIND [1] AS n CALL (n) { UNWIND [] AS m WITH count(m) + n AS c RETURN c AS z } RETURN z":            "[[1]]",
		"UNWIND [{a: 1}] AS n CALL (n) { UNWIND [1,2] AS m RETURN count(m) + n.a AS z } RETURN z":              "[[3]]",
		"UNWIND [1] AS n CALL (*) { UNWIND [1,2] AS m WITH count(m) + n AS c RETURN c AS z } RETURN z":         "[[3]]",
		"UNWIND [1] AS n CALL (n) { UNWIND [1,2] AS m RETURN collect(m) AS z ORDER BY n } RETURN z":            "[[[1 2]]]",
		"UNWIND [1] AS n CALL (n) { UNWIND [1,2] AS m WITH count(m) AS c WHERE n = 1 RETURN c AS z } RETURN z": "[[2]]",
		"UNWIND [1] AS n RETURN COLLECT { UNWIND [1,2] AS m RETURN count(m) + n } AS z":                        "[[[3]]]",
		"UNWIND [1] AS n RETURN COLLECT { UNWIND [] AS m RETURN count(m) + n } AS z":                           "[[[1]]]",
		// GrafQLite lets a subquery hide an outer variable, Neo4j does not.
		"UNWIND [1] AS n RETURN COLLECT { WITH 5 AS n WITH n, 2 AS m RETURN n + m } AS z": "[[[7]]]",
		"UNWIND [1] AS n RETURN COLLECT { WITH 2 AS m RETURN m + n AS n } AS z":           "[[[3]]]",
		"UNWIND [1] AS n RETURN COLLECT { UNWIND [5, 6] AS n WITH n RETURN n } AS z":      "[[[5 6]]]",
	} {
		for _, version := range []string{"5", "25"} {
			result, err := Exec(graph.New(), mustParse(t, "CYPHER "+version+" "+query))
			if err != nil {
				t.Errorf("CYPHER %s %s: %v", version, query, err)
			} else if got := fmt.Sprint(result.Rows); got != want {
				t.Errorf("CYPHER %s %s: %s, want %s", version, query, got, want)
			}
		}
	}
}

func TestOuterVariablesStayAfterNextInSubqueries(t *testing.T) {
	for query, want := range map[string]string{
		"UNWIND [1] AS x CALL (x) { RETURN 2 AS z NEXT RETURN x + z AS y } RETURN x, y": "[[1 3]]",
		"UNWIND [1] AS x CALL (*) { RETURN 2 AS z NEXT RETURN x + z AS y } RETURN x, y": "[[1 3]]",
		"UNWIND [1] AS x RETURN COLLECT { RETURN 2 AS z NEXT RETURN x + z AS y } AS y":  "[[[3]]]",
		// GrafQLite lets a subquery hide an outer variable, Neo4j does not.
		"UNWIND [1] AS x RETURN COLLECT { RETURN 2 AS x NEXT RETURN x AS y } AS y":  "[[[2]]]",
		"UNWIND [1] AS x CALL (x) { RETURN 2 AS x NEXT RETURN x AS y } RETURN x, y": "[[1 2]]",
	} {
		result, err := Exec(graph.New(), mustParse(t, "CYPHER 25 "+query))
		if err != nil {
			t.Errorf("%s: %v", query, err)
		} else if got := fmt.Sprint(result.Rows); got != want {
			t.Errorf("%s: %s, want %s", query, got, want)
		}
	}
}
