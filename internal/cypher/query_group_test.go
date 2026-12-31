package cypher

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestQueryGroups(t *testing.T) {
	const two = "UNWIND [1, 2] AS s "
	for query, want := range map[string]string{
		"{ RETURN 1 AS x NEXT RETURN x AS y }":                                                                               "[[1]]",
		"{ RETURN 1 AS x NEXT RETURN x AS y } UNION ALL { RETURN 2 AS x NEXT RETURN x AS y }":                                "[[1] [2]]",
		"{ RETURN 1 AS y } UNION ALL { RETURN 2 AS x NEXT RETURN x AS y }":                                                   "[[1] [2]]",
		"RETURN 1 AS y UNION ALL { RETURN 2 AS x NEXT RETURN x AS y }":                                                       "[[1] [2]]",
		"{ RETURN 1 AS x NEXT RETURN x AS y } UNION ALL RETURN 3 AS y NEXT RETURN y + 1 AS z":                                "[[2] [4]]",
		"{ RETURN 1 AS x UNION RETURN 2 AS x } NEXT RETURN x AS y":                                                           "[[1] [2]]",
		"RETURN 1 AS y UNION { RETURN 1 AS x UNION ALL RETURN 1 AS x NEXT RETURN x AS y }":                                   "[[1]]",
		"{ RETURN 1 AS a UNION RETURN 2 AS a } UNION ALL { RETURN 2 AS a UNION RETURN 2 AS a }":                              "[[1] [2] [2]]",
		"RETURN 2 AS a UNION ALL { RETURN 2 AS a UNION RETURN 2 AS a } UNION ALL { RETURN 3 AS a NEXT RETURN a + 1 AS a }":   "[[2] [2] [4]]",
		two + "RETURN s NEXT { RETURN s AS a UNION RETURN s + 1 AS a } NEXT RETURN sum(a) AS a":                              "[[6]]",
		two + "RETURN s NEXT { UNWIND [1, 2] AS t RETURN s, t } NEXT { RETURN count(*) AS c UNION RETURN min(s) AS c }":      "[[4] [1]]",
		two + "RETURN s NEXT { RETURN * } UNION { RETURN 9 AS s } NEXT { WHEN s = 9 THEN RETURN 1 AS z ELSE RETURN 2 AS z }": "[[2] [2] [1]]",
		two + "RETURN s NEXT { WHEN s = 1 THEN RETURN 'a' AS z ELSE RETURN 'b' AS z } UNION { RETURN collect(s) AS z }":      "[[a] [b] [[1 2]]]",
		"{ CREATE (:Nx) } NEXT RETURN 1 AS a":                                                                                "[[1]]",
		"{ MATCH (n:Nope) RETURN n } NEXT { RETURN count(n) AS c }":                                                          "[[0]]",
		"{ { RETURN 1 AS a } } NEXT { { { RETURN a + 1 AS b } NEXT RETURN b + 1 AS c } }":                                    "[[3]]",

		two + "CALL (s) { { RETURN 1 AS x NEXT RETURN s AS k } } RETURN s, k":                                                                               "[[1 1] [2 2]]",
		two + "CALL (s) { { RETURN 1 AS x UNION RETURN s AS x } NEXT RETURN sum(x) + s AS k } RETURN s, k":                                                  "[[1 2] [2 5]]",
		two + "CALL (s) { RETURN 1 AS x UNION RETURN s AS x NEXT { RETURN sum(x) + s AS k } } RETURN s, k":                                                  "[[1 2] [2 5]]",
		two + "CALL (s) { RETURN 1 AS x UNION RETURN s AS x NEXT { RETURN x AS k UNION RETURN sum(x) AS k NEXT RETURN k + s AS k } } RETURN s, k":           "[[1 2] [2 3] [2 4] [2 5]]",
		two + "CALL (s) { { RETURN s * 2 AS f NEXT RETURN s AS s2, f AS g } UNION { RETURN 1 AS s2, 2 AS g } } RETURN s, s2, g":                             "[[1 1 2] [2 2 4] [2 1 2]]",
		two + "RETURN COUNT { { RETURN 1 AS x UNION RETURN s AS x } } AS c":                                                                                 "[[1] [2]]",
		two + "RETURN COLLECT { { RETURN 1 AS x NEXT RETURN s AS x } UNION ALL { RETURN 7 AS x } } AS c":                                                    "[[[1 7]] [[2 7]]]",
		two + "RETURN EXISTS { { RETURN 1 AS x NEXT FILTER s = 1 RETURN s AS y } } AS c":                                                                    "[[true] [false]]",
		two + "CALL (s) { { CREATE (:Nx {s: s}) } UNION { CREATE (:Nx {s: s}) } } RETURN count(*) AS rows NEXT MATCH (n:Nx) RETURN rows, count(*) AS nodes": "[[2 4]]",
	} {
		if got := fmt.Sprint(run(t, graph.New(), "CYPHER 25 "+query).Rows); got != want {
			t.Errorf("%s: %s, want %s", query, got, want)
		}
	}
	for query, want := range map[string]string{
		"{ RETURN 1 AS a } UNION { RETURN 1 AS b } NEXT RETURN 1 AS x": "same return column names",
		"{ RETURN 1 AS x NEXT RETURN x AS y } UNION RETURN 1 AS x":     "same return column names",
		"RETURN 1 AS s NEXT { RETURN s AS f NEXT RETURN s }":           "Variable `s` not defined",
		"{ RETURN 1 AS a } RETURN 2 AS b":                              "Invalid input 'RETURN'",
		"{ RETURN 1 AS a NEXT RETURN a } }":                            "Invalid input '}'",
		"RETURN 1 AS a NEXT { }":                                       "Invalid input '}'",
		"{ RETURN 1 AS a } NEXT":                                       "Invalid input ''",
		"CALL (*) { { MATCH (n:Nope) } } RETURN 1 AS x":                "Query cannot conclude with MATCH",
		"CALL (*) { { RETURN 1 AS x } RETURN x } RETURN 1 AS x":        "Invalid input 'RETURN'",
		"CALL { { RETURN 1 AS x } } RETURN x":                          "Not possible to enclose { ... } in 'CALL { ... }'. Use 'CALL () { ... }' instead.",
		"CALL { { RETURN 1 AS x } UNION { RETURN 2 AS x } } RETURN x":  "Not possible to enclose { ... } in 'CALL { ... }'. Use 'CALL () { ... }' instead.",
	} {
		if err := runErr(t, graph.New(), "CYPHER 25 "+query); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %s", query, err, want)
		}
	}
	for _, query := range []string{"{ RETURN 1 AS x NEXT RETURN x }", "RETURN 1 AS x UNION { RETURN 1 AS x UNION ALL RETURN 1 AS x }"} {
		if err := runErr(t, graph.New(), "CYPHER 5 "+query); err == nil || !strings.Contains(err.Error(), "Cypher 25") {
			t.Errorf("%s: %v", query, err)
		}
	}
}
