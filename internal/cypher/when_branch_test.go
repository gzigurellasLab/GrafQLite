package cypher

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestWhenBranchesSeeOuterVariables(t *testing.T) {
	const two = "CYPHER 25 UNWIND [1, 2] AS s RETURN s, 'n' + s AS c NEXT "
	for query, want := range map[string]string{
		"WHEN true THEN { RETURN s + 1 AS q NEXT RETURN s + 1 AS s }":                                                            "[[2] [3]]",
		"WHEN true THEN { RETURN s + 1 AS q NEXT RETURN * }":                                                                     "[[2] [3]]",
		"WHEN true THEN { RETURN s + 1 AS q NEXT RETURN count(*) AS n, s }":                                                      "[[1 1] [1 2]]",
		"WHEN true THEN { RETURN s + 1 AS q NEXT RETURN count(*) + s AS n }":                                                     "[[2] [3]]",
		"WHEN true THEN { WITH 1 AS q RETURN s + q AS n }":                                                                       "[[2] [3]]",
		"WHEN true THEN WITH 1 AS q RETURN s + q AS n":                                                                           "[[2] [3]]",
		"WHEN true THEN { WITH 1 AS q RETURN * }":                                                                                "[[1] [1]]",
		"WHEN true THEN { WITH 1 AS s RETURN s }":                                                                                "[[1] [1]]",
		"WHEN true THEN { RETURN s + 1 AS s NEXT RETURN s + 1 AS s }":                                                            "[[3] [4]]",
		"WHEN true THEN { RETURN s UNION RETURN c AS s }":                                                                        "[[1] [n1] [2] [n2]]",
		"WHEN true THEN { RETURN s AS a UNION RETURN c AS a NEXT RETURN a, s }":                                                  "[[1 1] [n1 1] [2 2] [n2 2]]",
		"WHEN true THEN { RETURN s AS a UNION RETURN c AS a NEXT WHEN a = 1 THEN RETURN s + 5 AS k ELSE RETURN c AS k }":         "[[6] [n1] [n2] [n2]]",
		"WHEN true THEN { WHEN s = 1 THEN { RETURN 1 AS x NEXT RETURN c AS k } ELSE RETURN 0 AS k NEXT RETURN k, s AS t }":       "[[n1 1] [0 2]]",
		"WHEN true THEN { RETURN 1 AS x NEXT WHEN x = s THEN RETURN s AS s ELSE RETURN c AS s }":                                 "[[1] [n2]]",
		"WHEN true THEN { WHEN s = 1 THEN RETURN 5 AS s ELSE RETURN 6 AS s NEXT RETURN s, c }":                                   "[[5 n1] [6 n2]]",
		"WHEN true THEN { { RETURN s AS a NEXT RETURN c AS a } UNION { RETURN 0 AS a } }":                                        "[[n1] [0] [n2] [0]]",
		"WHEN s > 1 THEN { RETURN c AS c, 'a' AS t } ELSE { RETURN s * 2 AS f NEXT RETURN c AS c, 'b' + f AS t }":                "[[n1 b2] [n2 a]]",
		"WHEN s > 1 THEN { RETURN 1 AS x UNION RETURN 2 AS x } ELSE { WITH s AS x RETURN x + s AS x } NEXT RETURN count(*) AS n": "[[3]]",
	} {
		if got := fmt.Sprint(run(t, graph.New(), two+query).Rows); got != want {
			t.Errorf("%s: %s, want %s", query, got, want)
		}
	}
	for query, want := range map[string]string{
		"WHEN true THEN { RETURN * }":                          "RETURN * is not allowed when there are no variables in scope",
		"WHEN true THEN { RETURN 1 AS x NEXT RETURN y }":       "Variable `y` not defined",
		"WHEN true THEN { RETURN 1 AS x UNION RETURN 2 AS y }": "same return column names",
		"WHEN true THEN { MATCH (n) }":                         "Query cannot conclude with MATCH",
	} {
		if err := runErr(t, graph.New(), two+query); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %s", query, err, want)
		}
	}
}

func TestWhenBranchesThatWrite(t *testing.T) {
	g := graph.New()
	run(t, g, `CYPHER 25 UNWIND [1, 2] AS s RETURN s NEXT
		WHEN s = 1 THEN { CREATE (:One {s: s}) WITH 5 AS x CREATE (:Five {s: s + x}) }
		ELSE { CREATE (:Two {s: s}) UNION ALL CREATE (:Two {s: s}) }`)
	if got := fmt.Sprint(run(t, g, "MATCH (n) RETURN labels(n)[0] AS l, n.s AS s ORDER BY l, s").Rows); got != "[[Five 6] [One 1] [Two 2] [Two 2]]" {
		t.Error(got)
	}
}
