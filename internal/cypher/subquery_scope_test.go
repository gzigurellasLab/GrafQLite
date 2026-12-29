package cypher

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// CALL { ... } sees only the outer variables that its first WITH imports. A
// variable with the name of another outer variable is a new one.
func TestSubqueryWithoutScopeClauseHidesOuterVariables(t *testing.T) {
	for query, want := range map[string]string{
		"MATCH (n:N) CALL { MATCH (n:O) RETURN n.k AS x } RETURN n.k AS k, x ORDER BY k":                "[[1 3] [2 3]]",
		"MATCH (n:N) CALL { MATCH (n:O) RETURN count(n) AS c } RETURN n.k AS k, c ORDER BY k":           "[[1 1] [2 1]]",
		"MATCH (n:N) CALL { WITH n RETURN n.k AS x } RETURN n.k AS k, x ORDER BY k":                     "[[1 1] [2 2]]",
		"MATCH (n:N) WITH n, 5 AS o CALL { WITH n MATCH (o:O) RETURN o.k AS x } RETURN o, x ORDER BY x": "[[5 3] [5 3]]",
		"MATCH (n:N) CALL { UNWIND [7] AS n RETURN n AS x } RETURN n.k AS k, x ORDER BY k":              "[[1 7] [2 7]]",
		"MATCH (n:N) CALL (*) { RETURN n.k AS x } RETURN n.k AS k, x ORDER BY k":                        "[[1 1] [2 2]]",
		"MATCH (n:N) CALL { CREATE (n:New) } RETURN count(n) AS c":                                      "[[2]]",
	} {
		g := graph.New()
		for _, q := range []string{"CREATE (:N {k: 1}), (:N {k: 2}), (:O {k: 3})", query} {
			parsed, err := Parse(q)
			if err != nil {
				t.Fatalf("%s: %v", q, err)
			}
			result, err := Exec(g, parsed)
			if err != nil {
				t.Errorf("%s: %v", q, err)
				break
			}
			if q == query && fmt.Sprint(result.WireRows()) != want {
				t.Errorf("%s: %v, want %s", q, result.WireRows(), want)
			}
		}
	}
}
