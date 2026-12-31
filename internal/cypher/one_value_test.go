package cypher

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// Neo4j reads a value that is not a list as a list with this value.
func TestOneValueAsList(t *testing.T) {
	for query, want := range map[string]string{
		"UNWIND 1 AS x RETURN x":                                                                     "[[1]]",
		"UNWIND {a: 1} AS x RETURN x.a":                                                              "[[1]]",
		"UNWIND null AS x RETURN x":                                                                  "[]",
		"CYPHER 25 FOR x IN 'ab' RETURN x":                                                           "[[ab]]",
		"UNWIND [1, [2, 3], null, 'a'] AS v UNWIND v AS x RETURN x":                                  "[[1] [2] [3] [a]]",
		"MATCH (n:P) UNWIND n AS x RETURN x.k":                                                       "[[7]]",
		"WITH [1, 'a'] AS l WITH l[0] AS v RETURN [x IN v | x + 1]":                                  "[[[2]]]",
		"WITH [1, 'a'] AS l WITH l[0] AS v RETURN any(x IN v WHERE x = 1)":                           "[[true]]",
		"WITH [1, 'a'] AS l WITH l[1] AS v RETURN reduce(s = 0, x IN v | s + 1)":                     "[[1]]",
		"WITH [1, 'a'] AS l WITH l[0] AS v RETURN 1 IN v, 2 IN v, null IN v":                         "[[true false <nil>]]",
		"WITH [1, 'a'] AS l WITH l[0] AS v RETURN v[0..1], v[1..], tail(v)":                          "[[[1] [] []]]",
		"CYPHER 25 WITH [1, 'a'] AS l WITH l[0] AS v RETURN allReduce(s = 0, x IN v | s + 1, s < 2)": "[[true]]",
		"WITH [7, 'a'] AS l WITH l[0] AS v MATCH (n:P) WHERE n.k IN v RETURN n.k":                    "[[7]]",
	} {
		g := graph.New()
		run(t, g, "CREATE (:P {k: 7})")
		result, err := Exec(g, mustParse(t, query))
		if err != nil {
			t.Errorf("%s: %v", query, err)
		} else if got := fmt.Sprint(result.Rows); got != want {
			t.Errorf("%s: %s, want %s", query, got, want)
		}
	}
}

func TestForeachOverOneValue(t *testing.T) {
	for values, want := range map[string]string{
		"1":        "[[[1]]]",
		"'ab'":     "[[[ab]]]",
		"null":     "[[[]]]",
		"[1, [2]]": "[[[1 [2]]]]",
	} {
		g := graph.New()
		run(t, g, "FOREACH (x IN "+values+" | CREATE (:F {v: x}))")
		result, err := Exec(g, mustParse(t, "MATCH (n:F) RETURN collect(n.v)"))
		if err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprint(result.Rows); got != want {
			t.Errorf("%s: %s, want %s", values, got, want)
		}
	}
	g := graph.New()
	run(t, g, "CREATE (:P)")
	run(t, g, "MATCH (n:P) FOREACH (x IN n | SET x.k = 1)")
	if result, err := Exec(g, mustParse(t, "MATCH (n:P) RETURN n.k")); err != nil || fmt.Sprint(result.Rows) != "[[1]]" {
		t.Errorf("rows %v, error %v", result.Rows, err)
	}
}
