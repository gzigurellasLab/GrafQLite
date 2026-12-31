package cypher

import (
	"testing"
)

// No path leads to a node that an OPTIONAL MATCH did not find, not even from
// a node with a relationship to itself.
func TestNoPathToAMissingNode(t *testing.T) {
	g := fixture(t)
	run(t, g, "CREATE (a:Loop)-[:SELF]->(a)")
	for _, pattern := range []string{
		"shortestPath((n)-[:SELF*]-(missing))",
		"allShortestPaths((n)-[:SELF*]-(missing))",
		"shortestPath((missing)-[:SELF*]-(n))",
		"ANY (n)-[:SELF]-+(missing)",
		"ANY SHORTEST (n)-[:SELF]-{1,3}(missing)",
		"SHORTEST 2 (n)-[:SELF]-+(missing)",
		"ANY (n)-[:SELF]->*(missing)",
		"(n)-[:SELF*0..]-(missing)",
	} {
		query := "OPTIONAL MATCH (missing:Nowhere) MATCH p = " + pattern + " RETURN p"
		if rows := run(t, g, query).Rows; len(rows) != 0 {
			t.Errorf("%s\n  gives %d rows, want none", query, len(rows))
		}
	}
}
