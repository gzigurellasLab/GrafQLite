package cypher

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestExistsFunctionMatchesThePattern(t *testing.T) {
	g := graph.New()
	run(t, g, `CREATE (:T {x: 1})-[:R]->(:T {x: 2})-[:R]->(:T {x: 3})`)
	for query, want := range map[string]string{
		`MATCH (n:T) WHERE exists((n)-[:R]->()) RETURN n.x ORDER BY n.x`:                             "[[1] [2]]",
		`MATCH (n:T) WHERE NOT exists((n)-[:R]->()) RETURN n.x`:                                      "[[3]]",
		`MATCH (n:T) WHERE exists((n)-[:R]->(:T {x: 2})) RETURN n.x`:                                 "[[1]]",
		`MATCH (n:T) RETURN n.x AS x, exists((n)-[:R]->()) AS e ORDER BY x`:                          "[[1 true] [2 true] [3 false]]",
		`MATCH (n:T) RETURN CASE WHEN exists((n)-[:R]->()) THEN 1 ELSE 0 END AS c, n.x ORDER BY n.x`: "[[1 1] [1 2] [0 3]]",
		`OPTIONAL MATCH (n:Missing) RETURN exists((n)-[:R]->()) AS e`:                                "[[false]]",
		`MATCH (n:T) SET n.has = exists((n)-[:R]->()) RETURN n.has ORDER BY n.x`:                     "[[true] [true] [false]]",
	} {
		if got := fmt.Sprint(run(t, g, query).Rows); got != want {
			t.Errorf("%s = %s, want %s", query, got, want)
		}
	}
}

func TestExistsFunctionAcceptsOnlyPatterns(t *testing.T) {
	for query, want := range map[string]string{
		`MATCH (n) WHERE exists(n.x) RETURN n`:    "Please use `variable.property IS NOT NULL` instead",
		`MATCH (n) WHERE exists(n['x']) RETURN n`: "Please use `variable.property IS NOT NULL` instead",
		`MATCH (n) RETURN exists((n))`:            "Argument to exists(...) is not a pattern",
		`RETURN exists(null)`:                     "Argument to exists(...) is not a pattern",
	} {
		if _, err := Parse(query); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Parse(%s) = %v, want %q", query, err, want)
		}
	}
}
