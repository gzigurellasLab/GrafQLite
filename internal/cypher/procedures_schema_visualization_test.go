package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestSchemaVisualizationReturnsVirtualSchemaGraph(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE (:Person)-[:KNOWS]->(:Person), (:Person)-[:LIVES_IN]->(:City)`)); err != nil {
		t.Fatal(err)
	}
	nodeCount, relationshipCount := g.NodeCount(), g.RelCount()
	result, err := Exec(g, mustParse(t, `CALL db.schema.visualization()`))
	if err != nil {
		t.Fatal(err)
	}
	rows := result.RawRows
	if rows == nil {
		rows = result.Rows
	}
	if len(rows) != 1 || len(rows[0]) != 2 {
		t.Fatalf("schema visualization result shape = %#v", rows)
	}
	nodes, ok := rows[0][0].([]any)
	if !ok || len(nodes) != 2 {
		t.Fatalf("schema visualization nodes = %#v", rows[0][0])
	}
	nodeByLabel := make(map[string]*graph.Node, len(nodes))
	for _, value := range nodes {
		node, ok := value.(*graph.Node)
		if !ok {
			t.Fatalf("schema node has type %T", value)
		}
		label, _ := node.Props["name"].(string)
		if node.Deleted || len(node.Labels) != 1 || node.Labels[0] != "__SchemaLabel" {
			t.Fatalf("schema node identity = %#v", node)
		}
		nodeByLabel[label] = node
	}
	if nodeByLabel["Person"] == nil || nodeByLabel["City"] == nil {
		t.Fatalf("schema nodes by label = %#v", nodeByLabel)
	}
	relationships, ok := rows[0][1].([]any)
	if !ok || len(relationships) != 2 {
		t.Fatalf("schema visualization relationships = %#v", rows[0][1])
	}
	seen := map[string]bool{}
	for _, value := range relationships {
		rel, ok := value.(*graph.Relationship)
		if !ok {
			t.Fatalf("schema relationship has type %T", value)
		}
		if rel.VirtualStart == nil || rel.VirtualEnd == nil {
			t.Fatalf("schema relationship lacks virtual endpoints: %#v", rel)
		}
		name, _ := rel.Props["name"].(string)
		seen[name+":"+rel.VirtualStart.Props["name"].(string)+":"+rel.VirtualEnd.Props["name"].(string)] = true
	}
	if !seen["KNOWS:Person:Person"] || !seen["LIVES_IN:Person:City"] {
		t.Fatalf("schema relationship combinations = %#v", seen)
	}
	if g.NodeCount() != nodeCount || g.RelCount() != relationshipCount {
		t.Fatalf("schema visualization mutated graph: nodes %d->%d, rels %d->%d", nodeCount, g.NodeCount(), relationshipCount, g.RelCount())
	}
}

func TestSchemaVisualizationMetadataMatchesEntityTokens(t *testing.T) {
	tx := &Tx{params: Params{"context": []any{
		map[string]any{"labels": []any{"Person", "Employee"}, "name": "node-list"},
		map[string]any{"label": "Person", "labels": []string{"Ignored"}, "name": "node-single"},
		map[string]any{"relationshipTypes": []string{"KNOWS", "WORKS_WITH"}, "name": "relationship-list"},
		map[string]any{"labels": []any{42}, "name": "wrong-token-type"},
		"malformed-entry",
	}}}
	nodes := schemaVisualizationMetadata(tx, "NODE", "Person", "context")
	if len(nodes) != 2 || nodes[0].(map[string]any)["name"] != "node-list" || nodes[1].(map[string]any)["name"] != "node-single" {
		t.Fatalf("node schema metadata = %#v", nodes)
	}
	relationships := schemaVisualizationMetadata(tx, "RELATIONSHIP", "WORKS_WITH", "context")
	if len(relationships) != 1 || relationships[0].(map[string]any)["name"] != "relationship-list" {
		t.Fatalf("relationship schema metadata = %#v", relationships)
	}
	if got := schemaVisualizationMetadata(tx, "NODE", "Missing", "context"); len(got) != 0 {
		t.Fatalf("unmatched schema metadata = %#v", got)
	}
	if got := schemaVisualizationMetadata(tx, "NODE", "Person", "missing"); len(got) != 0 {
		t.Fatalf("missing context metadata = %#v", got)
	}
	tx.params["context"] = "not a list"
	if got := schemaVisualizationMetadata(tx, "NODE", "Person", "context"); len(got) != 0 {
		t.Fatalf("wrong-shaped context metadata = %#v", got)
	}
}
