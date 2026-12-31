package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The expected errors are those of Neo4j 2026.11, which adds a hint about a
// setting that we do not have.
func TestWritesNeedTheirNodes(t *testing.T) {
	const missing = "22N01 Expected the value NULL to be of type NODE, but was of type NULL."
	const optional = "CYPHER 25 OPTIONAL MATCH (a:Missing) "
	testExplainedErrors(t, []explainedError{
		{optional + "CREATE (a)-[r:T]->(b)", "argument", "Failed to create relationship `r`, node `a` is missing", "22G03", missing},
		{optional + "CREATE (b)<-[:T]-(a)", "argument", "Failed to create relationship, node `a` is missing", "22G03", missing},
		{optional + "CREATE p = (b)-[:S]->(c)-[r:T]->(a)", "argument", "Failed to create relationship `r`, node `a` is missing", "22G03", missing},
		{optional + "MERGE (a)-[r:T]->(b)", "argument", "Failed to create relationship `r`, node `a` is missing", "22G03", missing},
		{optional + "FOREACH (x IN [1] | MERGE (b)-[r:T]->(a))", "argument", "Failed to create relationship `r`, node `a` is missing", "22G03", missing},
		{"CYPHER 25 UNWIND [1, null] AS a CREATE (a)-[:T]->()", "type", "Expected to find a node at `a` but found Long(1) instead", "22G03", "22N01 Expected the value 1 to be of type NODE, but was of type INTEGER NOT NULL."},
		{"CYPHER 25 UNWIND [1, null] AS a DELETE a", "type", "Expected a Node, Relationship or Path, but got Long(1)", "22G03", "22N01 Expected the value 1 to be of type NODE, RELATIONSHIP or PATH, but was of type INTEGER NOT NULL."},
		{"CYPHER 25 UNWIND [{a: 'x'}] AS m DETACH DELETE m.a", "type", `Expected a Node, Relationship or Path, but got String("x")`, "22G03", "22N01 Expected the value 'x' to be of type NODE, RELATIONSHIP or PATH, but was of type STRING NOT NULL."},
	})

	g := graph.New()
	for _, query := range []string{
		"OPTIONAL MATCH (a:Missing) DELETE a",
		"CREATE (a)-[r:T]->(b) WITH [a, null, [r, b]] AS all DELETE all", // lists are an extension
	} {
		if _, err := Exec(g, mustParse(t, query)); err != nil {
			t.Errorf("%s: %v", query, err)
		}
	}
	if nodes := g.NodeCount(); nodes != 0 {
		t.Errorf("%d nodes are left", nodes)
	}
}
