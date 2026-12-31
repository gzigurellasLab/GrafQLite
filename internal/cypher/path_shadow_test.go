package cypher

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestPathVariableOfComprehensionHidesOuterOne(t *testing.T) {
	g := graph.New()
	run(t, g, "CREATE (:P {k: 1})-[:R]->(:P {k: 2})-[:R]->(:P {k: 3})")
	for expression, want := range map[string]string{
		"[n = (n)-->() | 1]":                                "[[1] [1] []]",
		"[n = (a)-->(b) | length(n)]":                       "[[1 1] [1 1] [1 1]]",
		"[p = (n)-->(p) | length(p)]":                       "[[1] [1] []]",
		"[p = (n)-->(m) | [p = (m)-->(z) | nodes(p)[0].k]]": "[[[2]] [[]] []]",
		"size([n = (n)-->() | n])":                          "[1 1 0]",
	} {
		result, err := Exec(g, mustParse(t, "MATCH (n) WITH n, 'abc' AS o ORDER BY n.k RETURN collect("+expression+")"))
		if err != nil {
			t.Errorf("%s: %v", expression, err)
		} else if got := fmt.Sprint(result.Rows[0][0]); got != want {
			t.Errorf("%s: %s, want %s", expression, got, want)
		}
	}
}
