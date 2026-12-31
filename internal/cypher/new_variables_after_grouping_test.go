package cypher

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestSubqueriesDeclareNewVariablesAfterGrouping(t *testing.T) {
	g := graph.New()
	run(t, g, "CREATE (:P {k: 1})-[:R]->(:P {k: 2})-[:R]->(:P {k: 3})")
	for query, want := range map[string]string{
		// n is a new variable, which matches each node.
		"WITH n.k AS a, count(*) AS c WHERE COUNT { (n)-->() } = 2":                              "[1 2 3]",
		"WITH n AS a, count(*) AS c WHERE COUNT { (n)-->() } = 2 WITH a.k AS a":                  "[1 2 3]",
		"WITH DISTINCT n.k AS a WHERE COUNT { MATCH (n {k: a})-->(m) } = 1":                      "[1 2]",
		"WITH DISTINCT n.k AS a WHERE EXISTS { MATCH (m {k: a}) WHERE EXISTS { (n)-->(m) } }":    "[2 3]",
		"WITH DISTINCT n.k AS a WHERE size([(n)-->(x) | x.k]) = 2":                               "[1 2 3]",
		"WITH DISTINCT n.k AS a ORDER BY COUNT { (n)-->() } + a DESC":                            "[3 2 1]",
		"WITH n.k AS a, count(*) AS c ORDER BY max(COUNT { (n)-->() }), a":                       "[3 1 2]",
		"WITH 5 AS q, n WITH n.k AS a, count(*) AS c WHERE EXISTS { (q:P) }":                     "[1 2 3]",
		"WITH DISTINCT n.k AS a WHERE any(n IN [{k: a}] WHERE EXISTS { (m {k: n.k + 1}) })":      "[1 2]",
		"MATCH p = (n)-->() WITH n.k AS a, count(*) AS c WHERE COUNT { MATCH p = (n)-->() } = 2": "[1 2]",
		// n is still the node.
		"WITH n, count(*) AS c WHERE COUNT { (n)-->() } = 1 WITH n.k AS a":                                 "[1 2]",
		"WITH n.k AS a WHERE COUNT { (n)-->() } = 1":                                                       "[1 2]",
		"CALL (n) { UNWIND [1, 1] AS i WITH DISTINCT i WHERE EXISTS { (n)-->() } RETURN i } WITH n.k AS a": "[1 2]",
	} {
		result, err := Exec(g, mustParse(t, "CYPHER 25 MATCH (n) WITH n ORDER BY n.k "+query+" RETURN collect(a)"))
		if err != nil {
			t.Errorf("%s: %v", query, err)
		} else if got := fmt.Sprint(result.Rows[0][0]); got != want {
			t.Errorf("%s: %s, want %s", query, got, want)
		}
	}
	for _, query := range []string{
		"MATCH (n) WITH DISTINCT n.k AS a WHERE EXISTS { MATCH (m) WHERE m.k = n.k } RETURN a",
		"MATCH (n) WITH n.k AS a, count(*) AS c ORDER BY COLLECT { MATCH (m) RETURN n.k } RETURN a",
	} {
		if status := gqlstatus.Of(runErr(t, g, query)); status == nil || status.Cause == nil || status.Cause.Code != "42N44" {
			t.Errorf("%s: %v", query, status)
		}
	}
}
