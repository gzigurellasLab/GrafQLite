package cypher

import (
	"testing"

	"github.com/gzigurella/GrafQLite/internal/graph"
)

func TestDynamicLabelsAndRelationshipTypes(t *testing.T) {
	g := graph.New()
	create, err := Parse(`WITH $label AS label, $typ AS typ CREATE (a:$(label) {name: "a"}), (b {name: "b"}), (a)-[r:$(typ)]->(b) RETURN labels(a) AS labels, type(r) AS typ`)
	if err != nil {
		t.Fatal(err)
	}
	result, err := ExecParams(g, create, Params{"label": "DynamicLabel", "typ": "DynamicType"})
	if err != nil {
		t.Fatal(err)
	}
	if got := result.Rows[0][0]; got == nil {
		t.Fatalf("dynamic labels = %#v", got)
	}
	if got := result.Rows[0][1]; got != "DynamicType" {
		t.Fatalf("dynamic relationship type = %#v", got)
	}

	match, err := Parse(`WITH $label AS label MATCH (n:$(label)) RETURN n.name AS name`)
	if err != nil {
		t.Fatal(err)
	}
	result, err = ExecParams(g, match, Params{"label": "DynamicLabel"})
	if err != nil {
		t.Fatal(err)
	}
	if result.RowCount() != 1 || result.Rows[0][0] != "a" {
		t.Fatalf("dynamic label match = %#v", result.Rows)
	}

	listLabels, err := Parse(`WITH $labels AS labels CREATE (n:$(labels)) RETURN labels(n) AS labels`)
	if err != nil {
		t.Fatal(err)
	}
	result, err = ExecParams(g, listLabels, Params{"labels": []any{"ListLabelA", "ListLabelB"}})
	if err != nil || result.RowCount() != 1 {
		t.Fatalf("dynamic label list = rows=%#v err=%v", result.Rows, err)
	}

	set, err := Parse(`WITH $label AS label MATCH (n {name: "b"}) SET n:$(label) RETURN labels(n) AS labels`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(g, set, Params{"label": "SetLabel"}); err != nil {
		t.Fatal(err)
	}
	if !dynamicHasLabel(g, "SetLabel") {
		t.Fatal("dynamic SET label was not applied")
	}
}

func TestDynamicRelationshipTypeList(t *testing.T) {
	g := graph.New()
	q, err := Parse(`CREATE (:DynRelList)-[:LIST_TYPE]->(:DynRelList) WITH ['LIST_TYPE'] AS types MATCH (a:DynRelList)-[r:$(types)]->(b:DynRelList) RETURN type(r) AS typ`)
	if err != nil {
		t.Fatal(err)
	}
	res, err := ExecParams(g, q, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.RowCount() != 1 || res.Rows[0][0] != "LIST_TYPE" {
		t.Fatalf("dynamic relationship type list = %#v, want LIST_TYPE", res.Rows)
	}
	q, err = Parse(`CREATE (:DynRelList)-[r:$(types)]->(:DynRelList)`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(g, q, map[string]any{"types": []any{"A", "B"}}); err == nil {
		t.Fatal("multi-type dynamic CREATE unexpectedly succeeded")
	}
	q, err = Parse(`CREATE (:DynRelList)-[:LIST_TYPE]->(:DynRelList) WITH $types AS types MATCH (a:DynRelList)-[r:$(types)]->(b:DynRelList) RETURN type(r) AS typ`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(g, q, map[string]any{"types": nil}); err == nil {
		t.Fatal("null dynamic relationship type silently became an empty match")
	}
}

func TestDynamicTokenNativeStringLists(t *testing.T) {
	g := graph.New()
	q, err := Parse(`WITH $labels AS labels CREATE (n:NativeKeep) SET n:$(labels) RETURN labels(n) AS labels`)
	if err != nil {
		t.Fatal(err)
	}
	res, err := ExecParams(g, q, map[string]any{"labels": []string{"NativeA", "NativeB"}})
	if err != nil {
		t.Fatalf("native dynamic label list: %v", err)
	}
	if res.RowCount() != 1 || !dynamicResultHasLabel(res.Rows[0][0], "NativeA") || !dynamicResultHasLabel(res.Rows[0][0], "NativeB") {
		t.Fatalf("native dynamic label list = %#v", res.Rows)
	}
	q, err = Parse(`WITH $types AS types CREATE (:NativeRel)-[r:$(types)]->(:NativeRel) RETURN type(r) AS typ`)
	if err != nil {
		t.Fatal(err)
	}
	res, err = ExecParams(g, q, map[string]any{"types": []string{"NativeType"}})
	if err != nil {
		t.Fatalf("native dynamic relationship list: %v", err)
	}
	if res.RowCount() != 1 || res.Rows[0][0] != "NativeType" {
		t.Fatalf("native dynamic relationship list = %#v", res.Rows)
	}
}

func TestDynamicTokenValidation(t *testing.T) {
	for _, query := range []string{
		"CREATE (n:$(1))",
		"CREATE (n:$(label)",
	} {
		if _, err := Parse(query); err == nil {
			t.Fatalf("Parse(%q) unexpectedly succeeded", query)
		}
	}
	for _, query := range []string{
		"WITH $label AS label CREATE (n:$(label))",
		"WITH $typ AS typ CREATE ()-[r:$(typ)]->()",
	} {
		parsed, err := Parse(query)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ExecParams(graph.New(), parsed, Params{"label": int64(1), "typ": int64(1)}); err == nil {
			t.Fatalf("ExecParams(%q) unexpectedly accepted a non-string token", query)
		}
	}
	for _, params := range []Params{
		{"labels": ""},
		{"labels": []any{int64(1)}},
	} {
		query, err := Parse(`WITH $labels AS labels CREATE (n:$(labels))`)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ExecParams(graph.New(), query, params); err == nil {
			t.Fatalf("ExecParams(%#v) unexpectedly accepted an invalid dynamic label", params)
		}
	}
}

func TestDynamicTokenNullMatchSurfacesTypeError(t *testing.T) {
	g := graph.New()
	query, err := Parse(`CREATE (:Known) WITH $label AS label MATCH (n:$(label)) RETURN count(n) AS c`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(g, query, Params{"label": nil}); err == nil {
		t.Fatal("null dynamic label silently became an empty match")
	}
}

func TestDynamicLabelInMergeOnCreate(t *testing.T) {
	g := graph.New()
	query, err := Parse(`WITH $label AS label MERGE (n:MergeDynamic) ON CREATE SET n:$(label) RETURN labels(n) AS labels`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(g, query, Params{"label": "CreatedDynamically"}); err != nil {
		t.Fatal(err)
	}
	if !dynamicHasLabel(g, "CreatedDynamically") {
		t.Fatal("dynamic ON CREATE label was not applied")
	}
}

func TestDynamicRemoveLabel(t *testing.T) {
	g := graph.New()
	query, err := Parse(`WITH $label AS label CREATE (n:Keep:Drop) REMOVE n:$(label) RETURN labels(n) AS labels`)
	if err != nil {
		t.Fatal(err)
	}
	result, err := ExecParams(g, query, Params{"label": "Drop"})
	if err != nil || result.RowCount() != 1 {
		t.Fatalf("dynamic REMOVE = rows=%#v err=%v", result.Rows, err)
	}
	if dynamicHasLabel(g, "Drop") {
		t.Fatal("dynamic REMOVE left the label on the node")
	}
}

func dynamicHasLabel(g *graph.Graph, want string) bool {
	for _, node := range g.Nodes() {
		for _, label := range node.Labels {
			if label == want {
				return true
			}
		}
	}
	return false
}

func dynamicResultHasLabel(value any, want string) bool {
	labels, ok := value.([]any)
	if !ok {
		return false
	}
	for _, label := range labels {
		if label == want {
			return true
		}
	}
	return false
}
