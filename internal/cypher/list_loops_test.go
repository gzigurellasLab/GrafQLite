package cypher

import (
	"fmt"
	"testing"
)

// Functions that go through a list must not copy the row for each element.
func TestLoopsOverListsDoNotCopyRows(t *testing.T) {
	g := fixture(t)
	for _, expression := range []string{
		"reduce(s = 0, x IN range(1, 10000) | s + x)",
		"size([x IN range(1, 10000) WHERE x > 5 | x])",
		"all(x IN range(1, 10000) WHERE x > 0)",
		"none(x IN range(1, 10000) WHERE x < 0)",
		"allReduce(s = 0, x IN range(1, 10000) | s + x, s > 0)",
	} {
		query := "CYPHER 25 WITH 1 AS a, 2 AS b, 3 AS c RETURN a + b + c, " + expression
		run(t, g, query)
		if allocations := testing.AllocsPerRun(3, func() { run(t, g, query) }); allocations > 25_000 {
			t.Errorf("%s: %.0f allocations", expression, allocations)
		}
	}
}

// Each element has its own value, also where the value is used later or the
// loops have the same names.
func TestElementsOfListLoopsStayApart(t *testing.T) {
	graph := fixture(t)
	for query, want := range map[string]string{
		"RETURN [x IN [1, 2] | [y IN [3, 4] | [x, y]]]":                                     "[[[[[1 3] [1 4]] [[2 3] [2 4]]]]]",
		"RETURN [x IN [1, 2] | [x IN [x, 5] | x]]":                                          "[[[[1 5] [2 5]]]]",
		"WITH 7 AS x RETURN [x IN [1, 2] | x], x":                                           "[[[1 2] 7]]",
		"RETURN reduce(s = [], x IN [1, 2] | s + reduce(s = x, x IN [s] | s * 10))":         "[[[10 20]]]",
		"RETURN [x IN [1, 2] | COLLECT { UNWIND [3, 4] AS y RETURN x * y }]":                "[[[[3 4] [6 8]]]]",
		"RETURN [x IN [1, 2] | {v: x, w: [z IN [x] WHERE any(x IN [z] WHERE x = z)]}][1].w": "[[[2]]]",
		"RETURN [x IN [1, null, 2] WHERE all(y IN [x] WHERE y = x) | x]":                    "[[[1 2]]]",
	} {
		if rows := fmt.Sprint(run(t, graph, query).Rows); rows != want {
			t.Errorf("%s: %s, want %s", query, rows, want)
		}
	}
}
