package cypher

import "testing"

// DELETE of a list is an extension: Neo4j needs FOREACH.
func TestDeleteList(t *testing.T) {
	for _, query := range []string{
		"MATCH (n) WITH collect(n) AS l DETACH DELETE l",
		"MATCH (n) OPTIONAL MATCH (n)-[r]->() WITH collect(r) + collect(n) AS l DETACH DELETE l",
		"MATCH (n) OPTIONAL MATCH ()-[r*]->() DETACH DELETE r, [n]",
	} {
		g := fixture(t)
		run(t, g, query)
		if left := run(t, g, "MATCH (n) RETURN count(n)").Rows[0][0]; left != int64(0) {
			t.Errorf("%s left %v nodes", query, left)
		}
	}
}
