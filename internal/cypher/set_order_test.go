package cypher

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// Consecutive assignments to properties of one target read the values from
// before the first of them, like in Neo4j.
func TestSetReadsValuesBeforeItWrites(t *testing.T) {
	for update, want := range map[string]string{
		"SET n.k = 5, n.j = n.k":                             "map[b:2 j:1 k:5]",
		"SET n.k = 5, n['j'] = n.k":                          "map[b:2 j:1 k:5]",
		"SET n.k = 5, (n).j = properties(m).k":               "map[b:2 j:1 k:5]",
		"SET n.a = n.k, n.k = n.b, n.b = n.a":                "map[a:1 k:2]",
		"SET n.k = null, n.j = n.k":                          "map[b:2 j:1]",
		"SET n.k = n.k + 1, n.k = n.k + 1":                   "map[b:2 k:2]",
		"SET n.k = 5, n[toString(n.k)] = 1":                  "map[5:1 b:2 k:5]",
		"WITH n, {a: n} AS l SET l.a.k = 5, l.a.j = l.a.k":   "map[b:2 j:1 k:5]",
		"FOREACH (x IN [1] | SET n.k = 5, n.j = n.k)":        "map[b:2 j:1 k:5]",
		"MERGE (o:A {k: 1}) ON MATCH SET o.k = 5, o.j = o.k": "map[b:2 j:1 k:5]",

		"SET n.k = 5 SET n.j = n.k":            "map[b:2 j:5 k:5]",
		"SET n.k = 5, m.j = n.k":               "map[b:2 j:5 k:5]",
		"SET n.k = 5, m.x = 1, n.j = n.k":      "map[b:2 j:5 k:5 x:1]",
		"SET n.k = 5, n:B, n.j = n.k":          "map[b:2 j:5 k:5]",
		"SET n += {k: 5}, n.j = n.k":           "map[b:2 j:5 k:5]",
		"SET n.k = 5, n += {j: n.k}":           "map[b:2 j:5 k:5]",
		"SET n.k = 5, n = {j: n.k}":            "map[j:5]",
		"WITH n, null AS o SET o.k = 5, n.j=1": "map[b:2 j:1 k:1]",
	} {
		g := graph.New()
		if _, err := Exec(g, mustParse(t, "CREATE (:A {k: 1, b: 2})")); err != nil {
			t.Fatal(err)
		}
		if _, err := Exec(g, mustParse(t, "MATCH (n:A) WITH n, n AS m "+update)); err != nil {
			t.Errorf("%s: %v", update, err)
			continue
		}
		result, err := Exec(g, mustParse(t, "MATCH (n:A) RETURN properties(n)"))
		if err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprint(result.RawRows[0][0]); got != want {
			t.Errorf("%s: got %s, want %s", update, got, want)
		}
	}
}

func TestRepeatedIncrementIsNoDelta(t *testing.T) {
	for update, want := range map[string]int{
		"SET n.k = n.k + 1":                1,
		"SET n.k = n.k + 1, n.j = 1":       1,
		"SET n.k = n.k + 1, n.k = n.k + 1": 0,
		"SET n.k = 5, n.k = n.k + 1":       0,
	} {
		g := graph.New()
		if _, err := Exec(g, mustParse(t, "CREATE (:A {k: 1})")); err != nil {
			t.Fatal(err)
		}
		if _, err := Exec(g, mustParse(t, "MATCH (n:A) "+update)); err != nil {
			t.Fatal(err)
		}
		if got := len(g.PropertyDeltas()); got != want {
			t.Errorf("%s: %d deltas, want %d", update, got, want)
		}
	}
}
