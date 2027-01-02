package cypher

import (
	"fmt"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The results are those of Neo4j 2026.11.
func TestShortestPathThatMeetsConditions(t *testing.T) {
	g := graph.New()
	run(t, g, `CREATE (a:A {id: 1})-[:R {w: 1}]->(b:B {id: 2})-[:R {w: 1}]->(c:C {id: 3}), (c)-[:S {w: 5}]->(a), (a)-[:S {w: 5}]->(c),
		(b)-[:S {w: 5}]->(:D {id: 4})-[:R]->(c)`)
	for pattern, want := range map[string]string{
		`p = shortestPath((a)-[*]->(c)) WHERE length(p) > 0`:                                      "[[[1 3]]]",
		`p = shortestPath((a)-[*]->(c)) WHERE length(p) > 1`:                                      "[[[1 2 3]]]",
		`p = shortestPath((a)-[*]->(c)) WHERE length(p) > 2`:                                      "[[[1 2 4 3]]]",
		`p = shortestPath((a)-[*]->(c)) WHERE length(p) > 9`:                                      "[]",
		`p = shortestPath((c)<-[*]-(a)) WHERE length(p) > 2`:                                      "[[[3 4 2 1]]]",
		`p = shortestPath((a)-[*]->(c)) WHERE length(p) > 2 AND c.id = 3`:                         "[[[1 2 4 3]]]",
		`p = shortestPath((a)-[*]->(c)) WHERE length(p) > 2 AND c.id = 4`:                         "[]",
		`p = shortestPath((a)-[*]->(c)) WHERE length(p) > a.id`:                                   "[[[1 2 3]]]",
		`p = shortestPath((a)-[*]->(c)) WHERE any(n IN nodes(p) WHERE n:B)`:                       "[[[1 2 3]]]",
		`p = shortestPath((a)-[*]->(c)) WHERE single(n IN nodes(p) WHERE n.id = 2)`:               "[[[1 2 3]]]",
		`p = shortestPath((a)-[*]->(c)) WHERE all(r IN relationships(p) WHERE r.w = 1)`:           "[[[1 2 3]]]",
		`p = shortestPath((a)-[*]->(c)) WHERE none(r IN relationships(p) WHERE r.w = 5)`:          "[[[1 2 3]]]",
		`p = shortestPath((a)-[*]->(c)) WHERE none(r IN relationships(p) WHERE r.w = 9)`:          "[[[1 3]]]",
		`p = shortestPath((a)-[*]->(c)) WHERE none(n IN nodes(p) WHERE n:C)`:                      "[]",
		`p = shortestPath((a)-[*]->(c)) WHERE reduce(s = 0, r IN relationships(p) | s + r.w) < 5`: "[[[1 2 3]]]",
		`p = shortestPath((a)-[*]->(c)) WHERE EXISTS { (b:B) WHERE b IN nodes(p) }`:               "[[[1 2 3]]]",
		`p = shortestPath((a)-[r*]->(c)) WHERE size(r) > 1`:                                       "[[[1 2 3]]]",
		`p = shortestPath((a)-[r*]->(c)) WHERE all(x IN r WHERE type(x) = 'R')`:                   "[[[1 2 3]]]",
		`p = shortestPath((a)-[*..2]->(c)) WHERE length(p) > 2`:                                   "[]",
		`p = shortestPath((a)-[*]-(c)) WHERE length(p) > 2`:                                       "[[[1 2 4 3]]]",
		`p = allShortestPaths((a)-[*]->(c)) WHERE length(p) > 1`:                                  "[[[1 2 3]]]",
		`p = allShortestPaths((a)-[*]-(c)) WHERE all(r IN relationships(p) WHERE r.w = 5)`:        "[[[1 3]] [[1 3]]]",
		`p = shortestPath((a)-[x]-(c)) WHERE startNode(relationships(p)[0]):C`:                    "[[[1 3]]]",
		`p = shortestPath((a)-[*]->(c)) WITH p WHERE length(p) > 1`:                               "[]",
		`p = shortestPath((a)-[*]->(c)), (c)-->(z) WHERE length(p) > z.id`:                        "[[[1 2 3]]]",
		`p = shortestPath((a)-[*]->(c)), (b:B) WHERE length(p) > b.id AND b IN nodes(p)`:          "[[[1 2 4 3]]]",
		`p = shortestPath((a)-[*]->(c)), (c)-->(z) WHERE length(p) > 1`:                           "[[[1 2 3]]]",
	} {
		query := "MATCH (a:A), (c:C) MATCH " + pattern + " RETURN [n IN nodes(p) | n.id] AS ids"
		if got := fmt.Sprint(run(t, g, query).Rows); got != want {
			t.Errorf("%s\n got %s\nwant %s", query, got, want)
		}
	}
	for query, want := range map[string]string{
		`MATCH p = shortestPath((a:A)-[*]->(c:C)) WHERE length(p) > 2 RETURN length(p) AS n LIMIT 1`:                                     "[[3]]",
		`MATCH (a:A), (c:C) OPTIONAL MATCH p = shortestPath((a)-[*]->(c)) WHERE length(p) > 2 RETURN length(p) AS n`:                     "[[3]]",
		`MATCH (a:A), (c:C) OPTIONAL MATCH p = shortestPath((a)-[*]->(c)) WHERE length(p) > 5 RETURN p`:                                  "[[<nil>]]",
		`MATCH (a:A), (c:C) RETURN EXISTS { MATCH p = shortestPath((a)-[*]->(c)) WHERE length(p) > 2 } AS found`:                         "[[true]]",
		`MATCH (a:A), (c:C) RETURN COUNT { MATCH p = allShortestPaths((a)-[*]->(c)) WHERE length(p) > 2 } AS found`:                      "[[1]]",
		`MATCH (c:C), (o:!C) MATCH p = shortestPath((o)-[*]->(c)) WHERE length(p) > 1 RETURN length(p) AS n ORDER BY o.id`:               "[[2] [2] [3]]",
		`MATCH p = shortestPath((o:!C)-[*]->(c:C)) WHERE length(p) > 1 RETURN length(p) AS n ORDER BY startNode(relationships(p)[0]).id`: "[[2] [2] [3]]",
	} {
		if got := fmt.Sprint(run(t, g, query).Rows); got != want {
			t.Errorf("%s\n got %s\nwant %s", query, got, want)
		}
	}
}

// A condition on each element is a part of the search, so that it does not try
// one path after the other.
func TestShortestPathAroundForbiddenNodes(t *testing.T) {
	g := graph.New()
	run(t, g, `UNWIND range(0, 30) AS x UNWIND range(0, 30) AS y CREATE (:P {x: x, y: y, wall: x = 15 AND y <> 30})`)
	run(t, g, `MATCH (a:P) MATCH (b:P {x: a.x + 1, y: a.y}) CREATE (a)-[:R]->(b)`)
	run(t, g, `MATCH (a:P) MATCH (b:P {x: a.x, y: a.y + 1}) CREATE (a)-[:R]->(b)`)
	started := time.Now()
	result := run(t, g, `MATCH (a:P {x: 0, y: 0}), (b:P {x: 30, y: 0}) MATCH p = shortestPath((a)-[*]-(b))
		WHERE none(n IN nodes(p) WHERE n.wall) RETURN length(p)`)
	if got := fmt.Sprint(result.Rows); got != "[[90]]" || time.Since(started) > 20*time.Second {
		t.Errorf("got %s after %s", got, time.Since(started))
	}
}

// With a condition on the greatest length, the search stops there.
func TestShortestPathWithGreatestLength(t *testing.T) {
	g := graph.New()
	run(t, g, `UNWIND range(1, 40) AS i CREATE (:P {i: i})`)
	run(t, g, `MATCH (a:P), (b:P) WHERE a.i < b.i AND b.i <= 30 CREATE (a)-[:R]->(b)`)
	run(t, g, `MATCH (a:P), (b:P) WHERE a.i = b.i - 1 AND b.i > 30 CREATE (a)-[:R]->(b)`)
	for _, condition := range []string{"length(p) <= $n", "length(p) < $n + 1", "length(p) = $n", "$n >= length(p)", "size(r) <= $n", "length(p) <= 10.5"} {
		result := runP(t, g, `MATCH (a:P {i: 1}), (b:P {i: 40}) MATCH p = shortestPath((a)-[r*]->(b)) WHERE `+condition+` RETURN p`, Params{"n": int64(10)})
		if len(result.Rows) != 0 {
			t.Errorf("%s: %v", condition, result.Rows)
		}
	}
}
