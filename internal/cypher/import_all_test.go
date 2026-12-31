package cypher

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The values were observed on Neo4j 5.26 and 2026.11.
func TestSubqueriesImportAllVariables(t *testing.T) {
	for query, want := range map[string]string{
		"UNWIND [1,2] AS x CALL { WITH * RETURN x + 1 AS c } RETURN x, c":                                 "[[1 2] [2 3]]",
		"UNWIND [1,2] AS x CALL { WITH * WITH x + 1 AS c RETURN c } RETURN x, c":                          "[[1 2] [2 3]]",
		"UNWIND [1,2] AS x CALL { WITH * RETURN 1 AS c } RETURN x, c":                                     "[[1 1] [2 1]]",
		"UNWIND [1,2] AS x CALL { WITH x AS x RETURN x + 1 AS c } RETURN x, c":                            "[[1 2] [2 3]]",
		"UNWIND [1,2] AS x CALL { WITH * RETURN x AS c UNION WITH x RETURN x + 1 AS c } RETURN x, c":      "[[1 1] [1 2] [2 2] [2 3]]",
		"UNWIND [1,2] AS x WITH x, x * 2 AS X CALL (x, X) { RETURN x + X AS c } RETURN x, X, c":           "[[1 2 3] [2 4 6]]",
		"UNWIND [1,2] AS x CALL (x, x) { RETURN x AS c } RETURN x, c":                                     "[[1 1] [2 2]]",
		"UNWIND [1,2] AS x CALL { WITH * CREATE (:Made {x: x}) } MATCH (m:Made) RETURN count(DISTINCT m)": "[[2]]",
		"CALL { WITH * RETURN 1 AS c } RETURN c":                                                          "[[1]]",
	} {
		result, err := Exec(graph.New(), mustParse(t, "CYPHER 25 "+query))
		if err != nil {
			t.Errorf("%s: %v", query, err)
		} else if got := fmt.Sprint(result.Rows); got != want {
			t.Errorf("%s: %s, want %s", query, got, want)
		}
	}
}
