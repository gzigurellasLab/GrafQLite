package cypher

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func shortestPathGraph(t *testing.T) *graph.Graph {
	g := graph.New()
	run(t, g, `CREATE (a:A {id: 1})-[:R]->(b:B {id: 2})-[:R]->(c:C {id: 3})-[:S]->(a), (:Alone)`)
	return g
}

// The results are those of Neo4j 2026.11 with the same setting.
func TestShortestPathWithTheSameEndsAllowed(t *testing.T) {
	if err := startWith(t, "dbms.cypher.forbid_shortestpath_common_nodes=false"); err != nil {
		t.Fatal(err)
	}
	g := shortestPathGraph(t)
	for query, want := range map[string]string{
		`MATCH p = shortestPath((a:A)-[*]->(a)) RETURN length(p)`:                               "[]",
		`MATCH p = allShortestPaths((a:A)-[*]->(a)) RETURN length(p)`:                           "[]",
		`MATCH p = shortestPath((a:A)-[*0..]->(a)) RETURN length(p)`:                            "[[0]]",
		`MATCH (a:A) OPTIONAL MATCH p = shortestPath((a)-[*]->(a)) RETURN p`:                    "[[<nil>]]",
		`MATCH (a:A) RETURN length(shortestPath((a)-[*]->(a))) AS n`:                            "[[3]]",
		`MATCH p = shortestPath((a:A)-[*]->(x)) RETURN length(p) AS n ORDER BY n`:               "[[1] [2]]",
		`MATCH p = shortestPath((a:A)-[*]->(x)) WHERE length(p) > 1 RETURN length(p) AS n`:      "[[2]]",
		`MATCH (a), (b) WHERE a.id = b.id MATCH p = shortestPath((a)-[*]->(b)) RETURN count(p)`: "[[0]]",
	} {
		if got := fmt.Sprint(run(t, g, query).Rows); got != want {
			t.Errorf("%s\n got %s\nwant %s", query, got, want)
		}
	}
}

func TestExhaustiveSearchForbidden(t *testing.T) {
	if err := startWith(t, "dbms.cypher.forbid_exhaustive_shortestpath=true"); err != nil {
		t.Fatal(err)
	}
	g := shortestPathGraph(t)
	for query, allowed := range map[string]bool{
		`MATCH (a:A), (c:C) MATCH p = shortestPath((a)-[*]->(c)) WHERE length(p) > 1 RETURN p`:                                   true,
		`MATCH (a:A), (c:C) MATCH p = shortestPath((a)-[*]->(c)) WHERE length(p) > 2 RETURN p`:                                   false,
		`MATCH (a:A), (c:C) OPTIONAL MATCH p = shortestPath((a)-[*]->(c)) WHERE length(p) > 2 RETURN p`:                          false,
		`MATCH (a:A), (c:C) MATCH p = allShortestPaths((a)-[*]->(c)) WHERE length(p) > 2 RETURN p`:                               false,
		`MATCH (a:A), (c:C) MATCH p = shortestPath((a)-[*..1]->(c)) WHERE length(p) > 2 RETURN p`:                                false,
		`MATCH (a:A), (c:Alone) MATCH p = shortestPath((a)-[*]->(c)) WHERE length(p) > 2 RETURN p`:                               false,
		`MATCH (a:A), (c:Alone) MATCH p = shortestPath((a)-[*]->(c)) RETURN p`:                                                   true,
		`MATCH (a:A), (c:C) MATCH p = shortestPath((a)-[*]->(c)) WHERE none(n IN nodes(p) WHERE n:B) RETURN p`:                   true,
		`MATCH (a:A), (c:C) MATCH p = shortestPath((a)-[*]->(c)) WHERE length(p) > 2 AND none(n IN nodes(p) WHERE n:B) RETURN p`: false,
		`MATCH (a:A), (c:C) MATCH p = shortestPath((a)-[*]->(c)) WHERE length(p) > 2 AND c.id = 9 RETURN p`:                      true,
	} {
		_, err := Exec(g, mustParse(t, query))
		if allowed != (err == nil) {
			t.Errorf("%s: %v", query, err)
		}
		if status := gqlstatus.Of(err); err != nil && (status == nil || status.Code != "51N22") {
			t.Errorf("%s: status %v", query, status)
		}
	}
}
