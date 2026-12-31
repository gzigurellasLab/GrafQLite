package db

import (
	"fmt"
	"path/filepath"
	"runtime"
	"testing"
)

// The cost of these queries depends on what they find or change, not on the
// size of the graph. Allocations stand for the cost, because times vary.
func TestCostsDoNotGrowWithTheGraph(t *testing.T) {
	queries := []string{
		"CREATE (:A {id: -%d})",
		"MATCH (a:A {id: %d}) SET a.z = 1",
		"MATCH (a:A {id: %d}) REMOVE a.z",
		"MATCH (a:A {id: %d}) SET a:Z",
		"MATCH (a:A {id: 100 + %d}) DETACH DELETE a",
		"MATCH (a:A {id: %d}) MERGE (a)-[:R]->(:B)",
		"MERGE (a:A {id: %d})",
		"MERGE (a:A {id: -1000 - %d})",
		"MATCH (a:A {id: %d}), (b:A {id: 77}) CREATE (a)-[:K {w: 1}]->(b)",
		"MATCH (a:A {id: %d}) RETURN a",
		"MATCH (a:A) WHERE a.id = -5 - %d RETURN a",
		"MATCH (a:A) WHERE a.id IN [%d, 5] RETURN a",
		"MATCH (a:A) WHERE a.id > 10 AND a.id < 12 + %d RETURN count(a)",
		"MATCH (a:A) WHERE a.id > %d RETURN a ORDER BY a.id LIMIT 5",
		"MATCH (a:A) WHERE a.name STARTS WITH 'n10%d' RETURN a LIMIT 3",
		"MATCH (a:A) WHERE a.name CONTAINS 'n77%d' RETURN a LIMIT 3",
		"MATCH (a:A {id: %d})-[:N]->(b) RETURN b",
		"MATCH (a:A {id: %d})-[:N*1..3]->(b) RETURN b",
		"MATCH (a:A {id: %d})<-[:N]-(b:A) RETURN b",
		"MATCH (a)-[r:N {w: %d}]->(b) RETURN r",
		"MATCH ()-[r:N]->() WHERE r.w > 10 AND r.w < 12 + %d RETURN r",
		"MATCH (a) WHERE elementId(a) = '%d' RETURN a",
		"MATCH (a) WHERE id(a) = %d RETURN a",
		"MATCH (a:A) RETURN count(a) + %d",
		"MATCH ()-[r:N]->() RETURN count(r) + %d",
		"MATCH (a:A) RETURN a.id + %d LIMIT 5",
		"MATCH p = shortestPath((a:A {id: %d})-[:N*]->(b:A {id: 12})) RETURN p",
		"MATCH (a:P) WHERE point.distance(a.p, point({x: %d, y: 0})) < 1 RETURN a",
		"CALL db.index.fulltext.queryNodes('fulltext', 'n%d') YIELD node RETURN node",
		"EXPLAIN MATCH (a:A {id: %d}) RETURN a",
	}
	small, large := queryCosts(t, 500, queries), queryCosts(t, 8000, queries)
	for i, query := range queries {
		if large[i] > 2*small[i]+500 {
			t.Errorf("%s makes %d allocations with 500 nodes and %d with 8,000", query, small[i], large[i])
		}
	}
}

// queryCosts returns the fewest allocations that a query and a write before it
// need in a graph with this many nodes of each label.
func queryCosts(t *testing.T, size int, queries []string) []uint64 {
	t.Helper()
	d, err := Open(filepath.Join(t.TempDir(), "graph.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, query := range []string{
		"CREATE CONSTRAINT FOR (a:A) REQUIRE a.id IS UNIQUE",
		"CREATE INDEX FOR (a:A) ON (a.name)",
		"CREATE TEXT INDEX FOR (a:A) ON (a.name)",
		"CREATE FULLTEXT INDEX fulltext FOR (a:A) ON EACH [a.name]",
		"CREATE INDEX FOR ()-[r:N]-() ON (r.w)",
		"CREATE POINT INDEX FOR (a:P) ON (a.p)",
		fmt.Sprintf("UNWIND range(1, %d) AS i CREATE (:A {id: i, name: 'n' + i}), (:P {p: point({x: i, y: 0})})", size),
		"MATCH (a:A) WITH a, a.id + 1 AS next MATCH (b:A {id: next}) CREATE (a)-[:N {w: a.id}]->(b)",
	} {
		mustQuery(t, d, query)
	}
	costs := make([]uint64, len(queries))
	for i, query := range queries {
		for round := 1; round <= 4; round++ {
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			mustQuery(t, d, "MATCH (a:A {id: 7}) SET a.seen = true, a.name = 'n7'")
			mustQuery(t, d, fmt.Sprintf(query, round))
			runtime.ReadMemStats(&after)
			if cost := after.Mallocs - before.Mallocs; round == 1 || cost < costs[i] {
				costs[i] = cost
			}
		}
	}
	return costs
}
