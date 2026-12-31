package cypher

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestResultAfterLabelsOfComprehension(t *testing.T) {
	g := graph.New()
	run(t, g, "CREATE (a:A {k: 1}), (b:A:B {k: 2}), (c:B {k: 3}), (a)-[:R]->(b), (a)-[:R]->(c), (a)-[:R]->(a)")
	const nodes = "MATCH (n) WITH n ORDER BY n.k WITH collect(n) AS l RETURN "
	const pattern = "MATCH (n {k: 1}) RETURN "
	for query, want := range map[string]string{
		nodes + "[x IN l WHERE x:A | x.k]":                          "[1 2]",
		nodes + "[x IN l WHERE x:A | 1]":                            "[1 1]",
		nodes + "size([x IN l WHERE x:A | x])":                      "2",
		nodes + "[x IN l WHERE x:A|B | x.k]":                        "[1 2 3]",
		nodes + "[x IN l WHERE x:A&B | x.k]":                        "[2]",
		nodes + "[x IN l WHERE NOT x:A | x.k]":                      "[3]",
		nodes + "[x IN l WHERE x IS A | x.k]":                       "[1 2]",
		nodes + "[x IN l WHERE x:A | 'a']":                          "[a a]",
		nodes + "[x IN l WHERE x:A | (x.k)]":                        "[1 2]",
		nodes + "[x IN l WHERE x:A | [x.k]]":                        "[[1] [2]]",
		nodes + "[x IN l WHERE x:A | -x.k]":                         "[-1 -2]",
		nodes + "[x IN l WHERE x:A | toUpper('a')]":                 "[A A]",
		nodes + "[x IN l WHERE x:A | CASE WHEN x:B THEN 1 END]":     "[<nil> 1]",
		nodes + "[x IN l WHERE x:A | size([y IN l WHERE y:B | y])]": "[2 2]",
		nodes + "[x IN l WHERE any(y IN [x] WHERE y:A|B) | x.k]":    "[1 2 3]",
		nodes + "size([x IN l WHERE x:A|!B])":                       "2",
		nodes + "size([x IN l WHERE x:B|%])":                        "3",
		nodes + "size([x IN l WHERE x:(A|B)])":                      "3",
		pattern + "size([(n)-->(m) WHERE m:A | 1])":                 "2",
		pattern + "coll.sort([(n)-->(m) WHERE m:A|B | m.k])":        "[1 2 3]",
		pattern + "coll.sort([(n)-->(m:A|B) WHERE m.k > 1 | m.k])":  "[2 3]",
		pattern + "coll.sort([p = (n)-->(m) WHERE m:B | m.k])":      "[2 3]",
		pattern + "size([(n)-->(m) WHERE m:B AND m:A | n])":         "1",
	} {
		result, err := Exec(g, mustParse(t, "CYPHER 25 "+query))
		if err != nil {
			t.Errorf("%s: %v", query, err)
		} else if got := fmt.Sprint(result.Rows[0][0]); got != want {
			t.Errorf("%s = %s, want %s", query, got, want)
		}
	}
}
