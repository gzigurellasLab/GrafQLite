package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// Neo4j 2026.11 gives these numbers. A MATCH uses a relationship once, but the
// patterns inside its WHERE may use it again.
func TestPatternsInWhereUseTheMatchedRelationships(t *testing.T) {
	for query, want := range map[string]int64{
		"MATCH (a)-[r]->(b) WHERE EXISTS { (a)-[:R]->(:A) } RETURN count(*)":                                               1,
		"MATCH (a)-[r]->(b) WHERE EXISTS { (a)-[]->() } RETURN count(*)":                                                   1,
		"MATCH (a)-[r]->(b) WHERE EXISTS { MATCH (a)-[:R]->(:A) } RETURN count(*)":                                         1,
		"MATCH (a)-[r]->(b) WHERE EXISTS { MATCH (a)-[:R]->(:A) RETURN 1 AS x } RETURN count(*)":                           1,
		"MATCH (a)-[r]->(b) WHERE COUNT { (a)-[:R]->(:A) } > 0 RETURN count(*)":                                            1,
		"MATCH (a)-[r]->(b) WHERE COUNT { (a)-[:R]->(:A) } = 1 RETURN count(*)":                                            1,
		"MATCH (a)-[r]->(b) WHERE (a)-[:R]->(:A) RETURN count(*)":                                                          1,
		"MATCH (a)-[r]->(b) WHERE size([(a)-[:R]->(:A) | 1]) = 1 RETURN count(*)":                                          1,
		"MATCH (a)-[r]->(b) WHERE COLLECT { MATCH (a)-[:R]->(:A) RETURN 1 } = [1] RETURN count(*)":                         1,
		"MATCH (a)-[r]->(b) WHERE NOT EXISTS { (a)-[:R]->(:A) } RETURN count(*)":                                           0,
		"MATCH (a)-[r]->(b WHERE EXISTS { ()-[:R]->(b) }) RETURN count(*)":                                                 1,
		"MATCH (a)-[]->(b) WHERE EXISTS { (a)-[:R]->(:A) } RETURN count(*)":                                                1,
		"MATCH (a)-[r]->(b) MATCH (a)-[:R]->(:A) RETURN count(*)":                                                          1,
		"MATCH (a)-[r]->(b) WHERE EXISTS { (a)-[r]->(:A) } RETURN count(*)":                                                1,
		"MATCH (a)-[r]->(b) WITH * WHERE EXISTS { (a)-[:R]->(:A) } RETURN count(*)":                                        1,
		"MATCH (a) WHERE EXISTS { (a)-[r]->(b) WHERE EXISTS { (a)-[:R]->(:A) } } RETURN count(*)":                          1,
		"MATCH (a)-[*1..2]->(b) WHERE EXISTS { (a)-[:R]->(:A) } RETURN count(*)":                                           1,
		"MATCH (a)-[r]->(b) WHERE all(x IN [1] WHERE EXISTS { (a)-[:R]->(:A) }) RETURN count(*)":                           1,
		"MATCH REPEATABLE ELEMENTS (a)-[r]-(b) WHERE (a)-[]-()-[]-() RETURN count(*)":                                      0,
		"MATCH REPEATABLE ELEMENTS (a)-[r]-(b) WHERE size([(a)-[]-()-[]-() | 1]) > 0 RETURN count(*)":                      0,
		"MATCH REPEATABLE ELEMENTS (a)-[r]-(b) WHERE EXISTS { (a)-[]-()-[]-() } RETURN count(*)":                           0,
		"MATCH REPEATABLE ELEMENTS (a)-[r]-(b) WHERE EXISTS { MATCH REPEATABLE ELEMENTS (a)-[]-()-[]-() } RETURN count(*)": 2,
		"MATCH (a)-[r]-(b) WHERE EXISTS { MATCH REPEATABLE ELEMENTS (a)-[]-()-[]-() } RETURN count(*)":                     2,
		"MATCH (a)-[r]->(b), (c)-[q]->(d) WHERE EXISTS { (a)-[:R]->(:A) } RETURN count(*)":                                 0,
		"MATCH (a)-[r]->(b) WHERE length(shortestPath((a)-[*]->(b))) = 1 RETURN count(*)":                                  1,
		"MATCH (a), (b), p = (a)-[r]->(b) WHERE length(allShortestPaths((a)-[*]->(b))[0]) = 1 RETURN count(*)":             1,
		"MATCH (a)-[r:R WHERE EXISTS { (a)-[r]->() }]->(b) RETURN count(*)":                                                1,
		"MATCH (a)-[r:R WHERE EXISTS { (a)-[:R]->() }]->(b) RETURN count(*)":                                               1,
		"MATCH (a) ((x)-[r]->(y) WHERE EXISTS { (x)-[:R]->() })+ (b) RETURN count(*)":                                      1,
		"MATCH (a)-[r]->(b) SET a.z = COUNT { (a)-->() } RETURN a.z":                                                       1,
		"OPTIONAL MATCH (a)-[r]->(b) WHERE EXISTS { (a)-[:R]->(:A) } RETURN count(a)":                                      1,
	} {
		g := graph.New()
		run(t, g, "CREATE (:A {id: 1})-[:R]->(:A {id: 2})")
		if got := run(t, g, "CYPHER 25 "+query).Rows[0][0]; got != want {
			t.Errorf("%s = %v, want %d", query, got, want)
		}
	}
}
