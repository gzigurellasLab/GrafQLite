package cypher

import (
	"fmt"
	"testing"
)

// An acyclic path does not visit a node twice, so a pattern that names the
// same node in two places finds nothing, not even the path without
// relationships.
func TestAcyclicPathThatRepeatsANode(t *testing.T) {
	g := fixture(t)
	run(t, g, "CREATE (a:Place {k: 1})-[:TO]->(b:Place {k: 2})-[:TO]->(a)")
	for query, want := range map[string]string{
		"MATCH ACYCLIC (n:Place)-[:TO]->{0,1}(n) RETURN count(*)":                           "0",
		"MATCH ACYCLIC (n:Place)-[:TO]->*(m)-[:TO]->*(m) RETURN count(*)":                   "0",
		"MATCH ANY ACYCLIC (n:Place) (()-[:TO]->()){,3} (n) RETURN count(*)":                "0",
		"MATCH (n:Place) MATCH SHORTEST 2 ACYCLIC (n)-[:TO]->*(n) RETURN count(*)":          "0",
		"MATCH (n:Place {k: 1}) RETURN EXISTS { ACYCLIC (n)-[:TO]->*(n) }":                  "false",
		"OPTIONAL MATCH ACYCLIC (n:Place)-[:TO]->{0,1}(n) RETURN n IS NULL":                 "true",
		"MATCH (n:Place) MATCH ACYCLIC (n)-[:TO]->*(m) WHERE m = n RETURN count(*)":         "2",
		"MATCH (n:Place), (m:Place {k: n.k}) MATCH ACYCLIC (n)-[:TO]->*(m) RETURN count(*)": "2",
		"MATCH (n:Place {k: 1}) MATCH p = TRAIL (n)-[:TO]->*(n) RETURN sum(length(p))":      "2",
	} {
		result := run(t, g, "CYPHER 25 "+query)
		if len(result.Rows) != 1 || fmt.Sprint(result.Rows[0][0]) != want {
			t.Errorf("%s\n  gives %v, want %s", query, result.Rows, want)
		}
	}
}

// A relationship from a node to itself is a cycle, however the relationship
// is found.
func TestAcyclicPathWithoutSelfRelationships(t *testing.T) {
	g := fixture(t)
	run(t, g, "CREATE (a:Place {k: 1})-[:TO {w: 1}]->(b:Place {k: 2}), (b)-[:TO {w: 1}]->(b)")
	for _, query := range []string{
		"MATCH ACYCLIC (a)-[r:TO]->(b) RETURN count(*)",
		"MATCH ACYCLIC (a:Place)-[r]->(b) RETURN count(*)",
		"MATCH ACYCLIC (a:Place)-[r:TO]->(b:Place) RETURN count(*)",
		"MATCH (a:Place) MATCH ACYCLIC (a)-[r:TO]->(b:Place) RETURN count(*)",
		"MATCH p = ACYCLIC (a)-[r:TO]->(b) RETURN count(p)",
		"MATCH ACYCLIC (a:Place)<-[r:TO]-(b) RETURN count(*)",
		"MATCH ACYCLIC (a)-[r:TO]->(b) WHERE r.w = 1 RETURN count(*)",
		"MATCH ACYCLIC (a)-[r:TO {w: 1}]->(b) RETURN count(*)",
		"UNWIND [1] AS x MATCH ACYCLIC (a)-[r:TO]->(b) RETURN count(*)",
		"MATCH (a) MATCH ACYCLIC (a)-[r:TO]->(b) RETURN count(*)",
		"MATCH (a), (b) MATCH ACYCLIC (a)-[r:TO]->(b) RETURN count(*)",
		"MATCH ANY ACYCLIC (a)-[r:TO]->(b) RETURN count(*)",
		"RETURN COUNT { ACYCLIC (a)-[r:TO]->(b) }",
		"MATCH ()-[r]->() MATCH ACYCLIC (a:Place)-[r]->(b) RETURN count(*)",
	} {
		if got := run(t, g, "CYPHER 25 "+query).Rows[0][0]; got != int64(1) {
			t.Errorf("%s\n  gives %v, want 1", query, got)
		}
	}
}
