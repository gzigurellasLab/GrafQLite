package cypher

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestBoundRelationshipLists(t *testing.T) {
	g := graph.New()
	run(t, g, "CREATE (a:Q {n: 'a'})-[:K {i: 1}]->(b:Q {n: 'b'})-[:L {i: 2}]->(c:Q {n: 'c'}), (b)-[:S {i: 3}]->(b)")
	const lists = "MATCH (a:Q {n: 'a'})-[r*0..2]->(b) "
	const columns = " RETURN c.n, d.n, size(r) AS s ORDER BY s, c.n, d.n"
	for query, want := range map[string]string{
		lists + "MATCH (c)-[r*2..3]->(d)" + columns:                     "[[a b 2] [a c 2]]",
		lists + "MATCH (c)-[r*1]->(d)" + columns:                        "[[a b 1]]",
		lists + "MATCH (c)-[r*]->(d)" + columns:                         "[[a b 1] [a b 2] [a c 2]]",
		lists + "MATCH (c)-[r*0]->(d)" + columns:                        "[[a a 0] [b b 0] [c c 0]]",
		lists + "MATCH (c)-[r*..1]->(d)" + columns:                      "[[a b 1]]",
		lists + "MATCH (c)-[r:K*]->(d)" + columns:                       "[[a b 1]]",
		lists + "MATCH (c)-[r:K|L*]->(d)" + columns:                     "[[a b 1] [a c 2]]",
		lists + "MATCH (c)-[r* {i: 1}]->(d)" + columns:                  "[[a b 1]]",
		lists + "MATCH (c)-[r*1..1]-(d)" + columns:                      "[[a b 1] [b a 1]]",
		lists + "MATCH (c)-[r*2..2]-(d)" + columns:                      "[[a b 2] [a c 2]]",
		lists + "MATCH (c)<-[r*2..2]-(d)" + columns:                     "[]",
		lists + "MATCH p = (c)-[r*2..2]->(d) RETURN length(p), size(r)": "[[2 2] [2 2]]",
		lists + "OPTIONAL MATCH (c)-[r*2..2]->(d {n: 'c'})" + columns:   "[[<nil> <nil> 0] [<nil> <nil> 1] [a c 2] [<nil> <nil> 2]]",
		lists + "MATCH (c)-[x:K]->(), (c)-[r*]->(d)" + columns:          "[]",
		lists + "WITH a, b, r WHERE size(r) = 2 AND EXISTS { (a)-[r*2..3]->(b) } AND NOT EXISTS { (a)-[r*3..3]->(b) } RETURN b.n ORDER BY b.n": "[[b] [c]]",
		"WITH null AS r MATCH (c:Q)-[r*0..]->(d) RETURN c.n, d.n":                                                                              "[]",
		"WITH [] AS r MATCH (c:Q)-[r*]->(d) RETURN c.n, d.n":                                                                                   "[]",
		"MATCH (:Q)-[x:S]->() WITH [x, x] AS r MATCH (c)-[r*]->(d) RETURN c.n, d.n":                                                            "[]",
		"MATCH (:Q)-[x:S]->() WITH [x, null] AS r MATCH (c)-[r*]->(d) RETURN c.n, d.n":                                                         "[]",
		"MATCH (:Q)-[x:K|L]->() WITH x ORDER BY x.i WITH collect(x) AS r MATCH (c)-[r*2]->(d) RETURN c.n, d.n":                                 "[[a c]]",
	} {
		if got := fmt.Sprint(run(t, g, query).Rows); got != want {
			t.Errorf("%s: %s, want %s", query, got, want)
		}
	}
}
