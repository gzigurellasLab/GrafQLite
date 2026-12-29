package cypher

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// ORDER BY, SKIP and LIMIT are clauses, so a query can repeat them in any
// order. The expected values come from Neo4j 5.26.
func TestOrderAndPageClausesCanRepeat(t *testing.T) {
	for clauses, want := range map[string]string{
		"LIMIT 2 LIMIT 1 RETURN x":                                   "[[3]]",
		"SKIP 1 SKIP 1 RETURN x":                                     "[[2]]",
		"OFFSET 1 OFFSET 1 RETURN x":                                 "[[2]]",
		"LIMIT 2 SKIP 1 RETURN x":                                    "[[1]]",
		"LIMIT 2 ORDER BY x RETURN x":                                "[[1] [3]]",
		"SKIP 1 ORDER BY x RETURN x":                                 "[[1] [2]]",
		"ORDER BY x ORDER BY x DESC RETURN x":                        "[[3] [2] [1]]",
		"ORDER BY x LIMIT 2 ORDER BY x DESC LIMIT 1 RETURN x":        "[[2]]",
		"ORDER BY x SKIP 1 LIMIT 1 ORDER BY x RETURN x":              "[[2]]",
		"WITH x ORDER BY x LIMIT 2 LIMIT 1 RETURN x":                 "[[1]]",
		"WITH x ORDER BY x DESC LIMIT 3 ORDER BY x LIMIT 1 RETURN x": "[[1]]",
		"WITH x LIMIT 2 WHERE x < 3 LIMIT 1 RETURN x":                "[[1]]",
		"RETURN x LIMIT 2 LIMIT 1":                                   "error",
		"RETURN x LIMIT 2 SKIP 1":                                    "error",
		"RETURN x LIMIT 2 ORDER BY x":                                "error",
		"RETURN x ORDER BY x ORDER BY x":                             "error",
		"RETURN x SKIP 1 ORDER BY x":                                 "error",
	} {
		query := "UNWIND [3, 1, 2] AS x " + clauses
		parsed, err := Parse(query)
		var result *Result
		if err == nil {
			result, err = Exec(graph.New(), parsed)
		}
		got := "error"
		if err == nil {
			got = fmt.Sprint(result.Rows)
		}
		if got != want {
			t.Errorf("%s = %s (%v), want %s", query, got, err, want)
		}
	}
}
