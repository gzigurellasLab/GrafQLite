package cypher

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The results are those of Neo4j 2026.11 with the same setting.
func TestLenientCreateSkipsRelationshipsWithoutNode(t *testing.T) {
	const begin = "MATCH (a:A) OPTIONAL MATCH (x:Nope) "
	for clauses, want := range map[string]string{
		"CREATE (a)-[r:T]->(x) RETURN a.id, r, x":                                 "[[1 <nil> <nil>]] 1 0",
		"CREATE (x)-[r:T]->(x) RETURN r":                                          "[[<nil>]] 1 0",
		"CREATE p = (a)-[r:T]->(x) RETURN p":                                      "[[<nil>]] 1 0",
		"CREATE (a)-[r:T]->(x)-[q:U]->(:New) RETURN r, q":                         "[[<nil> <nil>]] 2 0",
		"CREATE (a)-[r:T]->(:New)<-[q:U]-(x) RETURN r IS NULL, q":                 "[[false <nil>]] 2 1",
		"CREATE (a)-[r:T {k: 1 / 0}]->(x) RETURN r":                               "[[<nil>]] 1 0",
		"CREATE (a)-[r:T]->(x) SET r.k = 2 RETURN r":                              "[[<nil>]] 1 0",
		"MERGE (a)-[r:T]->(x) RETURN a.id, r, x":                                  "[[1 <nil> <nil>]] 1 0",
		"MERGE (a)-[r:T]->(x) ON CREATE SET a.made = 1, r.k = 2 RETURN a.made, r": "[[1 <nil>]] 1 0",
		"MERGE p = (a)-[r:T]->(x)-[:U]->(:New) RETURN p":                          "[[<nil>]] 2 0",
		"FOREACH (i IN [1] | CREATE (a)-[:T]->(x)) RETURN a.id":                   "[[1]] 1 0",
	} {
		g := graph.New()
		run(t, g, "CREATE (:A {id: 1})")
		if _, err := Exec(g, mustParse(t, begin+clauses)); err == nil {
			t.Errorf("%s: no error with the default", clauses)
		}
		if err := startWith(t, "dbms.cypher.lenient_create_relationship=true"); err != nil {
			t.Fatal(err)
		}
		g = graph.New()
		run(t, g, "CREATE (:A {id: 1})")
		result := run(t, g, begin+clauses)
		if got := fmt.Sprint(result.Rows, g.NodeCount(), g.RelCount()); got != want {
			t.Errorf("%s\n got %s\nwant %s", clauses, got, want)
		}
		settingNamed("dbms.cypher.lenient_create_relationship").startup = ""
	}
}
