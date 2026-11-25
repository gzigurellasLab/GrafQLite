package cypher

import (
	"testing"

	"github.com/gzigurella/GrafQLite/internal/graph"
)

func TestDirectedRepeatedNodeVariableCountsOnlySelfRelationships(t *testing.T) {
	g := graph.New()
	run(t, g, `CREATE (a:A)-[:LOOP]->(a), ()-[:T]->()`)
	result := run(t, g, `MATCH (n)-[r]->(n) RETURN count(r)`)
	if len(result.Rows) != 1 || result.Rows[0][0] != int64(1) {
		t.Fatalf("directed self-relationship count = %#v, want [[1]]", result.Rows)
	}
}
