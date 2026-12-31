package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestShortestPathSharesRelationshipsWithOtherPatterns(t *testing.T) {
	g := graph.New()
	run(t, g, "CREATE (a {id: 1}), (b {id: 2}), (a)-[:R]->(b), (b)-[:S]->(a)")
	const ends = "MATCH (a {id: 1}), (b {id: 2}) "
	for query, want := range map[string]int64{
		"MATCH (a)-[r:R]->(b), p = shortestPath((a)-[:R*..3]-(b))":                                     1,
		"MATCH p = shortestPath((a)-[:R*..3]-(b)), (a)-[r]-(b)":                                        2,
		"MATCH (a)-[r:R]->(b), p = allShortestPaths((a)-[*..3]-(b))":                                   2,
		"MATCH p = shortestPath((a)-[:R*..3]-(b)), q = shortestPath((a)-[:R*..3]-(b))":                 1,
		"OPTIONAL MATCH (a)-[r:R]->(b), p = shortestPath((a)-[:R*..3]-(b)) WITH * WHERE p IS NOT NULL": 1,
		"MATCH (a)-[r:R]->(b), p = shortestPath((a)-[:R*..3]-(b)), (a)-[s:R]->(b)":                     0,
		"MATCH (a)-[r:R]->(b), p = (a)-[:R*..3]-(b)":                                                   0,
	} {
		if got := run(t, g, ends+query+" RETURN count(*)").Rows[0][0]; got != want {
			t.Errorf("%s: %v, want %d", query, got, want)
		}
	}
}
