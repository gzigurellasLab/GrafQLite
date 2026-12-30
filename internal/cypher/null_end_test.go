package cypher

import "testing"

func TestPathsToANullNode(t *testing.T) {
	g := fixture(t)
	for _, pattern := range []string{
		"(a)-[*]->(b)", "(a)-->+(b)", "p = (a)-[*0..2]-(b)", "(a)-[*2]->(b)-->(c)",
		"ANY SHORTEST (a)-->+(b)", "SHORTEST 2 (a)-[*]->(b)", "shortestPath((a)-[*]->(b))",
	} {
		query := "OPTIONAL MATCH (b:Nope) MATCH " + pattern + " RETURN count(*)"
		if got := run(t, g, query).Rows[0][0]; got != int64(0) {
			t.Errorf("%s = %v", query, got)
		}
	}
}
