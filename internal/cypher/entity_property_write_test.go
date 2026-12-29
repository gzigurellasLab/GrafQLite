package cypher

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestKeysAndPropertiesRespectEntityPropertyVisibility(t *testing.T) {
	g := graph.New()
	nodeID, err := g.AddNode([]string{"PropertyVisibilityNode"}, graph.Properties{
		"name": "Ada", "secret": "hidden",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddRel("PropertyVisibilityRelationship", nodeID, nodeID, graph.Properties{
		"since": int64(2020), "secret": "hidden",
	}); err != nil {
		t.Fatal(err)
	}
	filter := EntityPropertyAccessFilter(func(kind string, entity any, property string, _ *graph.Graph) (bool, error) {
		switch kind {
		case "NODE":
			if _, ok := entity.(*graph.Node); !ok {
				return false, nil
			}
		case "RELATIONSHIP":
			if _, ok := entity.(*graph.Relationship); !ok {
				return false, nil
			}
		default:
			return false, nil
		}
		return property != "secret", nil
	})
	result, err := ExecParams(g, mustParse(t, `MATCH (n:PropertyVisibilityNode)-[r:PropertyVisibilityRelationship]->(n)
		RETURN keys(n), properties(n), keys(r), properties(r)`), Params{EntityPropertyAccessFilterParam: filter})
	if err != nil {
		t.Fatal(err)
	}
	want := [][]any{{
		[]any{"name"}, map[string]any{"name": "Ada"},
		[]any{"since"}, map[string]any{"since": int64(2020)},
	}}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("keys()/properties() exposed unreadable properties: got %#v, want %#v", result.Rows, want)
	}
	nested, err := ExecParams(g, mustParse(t, `MATCH (n:PropertyVisibilityNode)-[r:PropertyVisibilityRelationship]->(n)
		RETURN collect(properties(n)), collect(properties(r)),
		       [item IN [n] | properties(item)], [item IN [r] | properties(item)]`), Params{EntityPropertyAccessFilterParam: filter})
	if err != nil {
		t.Fatal(err)
	}
	wantNested := [][]any{{
		[]any{map[string]any{"name": "Ada"}},
		[]any{map[string]any{"since": int64(2020)}},
		[]any{map[string]any{"name": "Ada"}},
		[]any{map[string]any{"since": int64(2020)}},
	}}
	if !reflect.DeepEqual(nested.Rows, wantNested) {
		t.Fatalf("nested properties() exposed unreadable properties: got %#v, want %#v", nested.Rows, wantNested)
	}
	if visible, err := visibleEntityProperties(nil, g.Node(nodeID)); err != nil || !reflect.DeepEqual(visible, map[string]any{"name": "Ada", "secret": "hidden"}) {
		t.Fatalf("unfiltered node properties = %#v, err=%v", visible, err)
	}
	if visible, err := visibleEntityProperties(NewEvalCtx(g, nil), "not an entity"); err != nil || visible != nil {
		t.Fatalf("non-entity properties = %#v, err=%v; want nil, nil", visible, err)
	}
	if allowed, err := propertyVisible(nil, g.Node(nodeID), "secret"); err != nil || !allowed {
		t.Fatalf("nil-context propertyVisible = %v, %v; want true, nil", allowed, err)
	}
	if allowed, err := propertyVisible(&EvalCtx{}, g.Rel(g.AllRelIDs()[0]), "secret"); err != nil || !allowed {
		t.Fatalf("unfiltered relationship propertyVisible = %v, %v; want true, nil", allowed, err)
	}
	if allowed, err := propertyVisible(NewEvalCtx(g, nil), "not an entity", "secret"); err != nil || !allowed {
		t.Fatalf("non-entity propertyVisible = %v, %v; want true, nil", allowed, err)
	}
	if properties, ok := graphEntityProperties("not an entity"); ok || properties != nil {
		t.Fatalf("graphEntityProperties(non-entity) = %#v, %v; want nil, false", properties, ok)
	}

	filterError := EntityPropertyAccessFilter(func(_ string, _ any, property string, _ *graph.Graph) (bool, error) {
		if property == "secret" {
			return false, fmt.Errorf("property visibility unavailable")
		}
		return true, nil
	})
	if _, err := ExecParams(g, mustParse(t, `MATCH (n:PropertyVisibilityNode) RETURN properties(n)`), Params{EntityPropertyAccessFilterParam: filterError}); err == nil {
		t.Fatal("properties() ignored a property-visibility error")
	}
}

func TestEntityPropertyWriteTrackerScopesSameQueryReadsToWrittenEntityProperty(t *testing.T) {
	g := graph.New()
	nodeID, err := g.AddNode([]string{"Person"}, graph.Properties{"email": "old@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	node := g.Node(nodeID)
	relID, err := g.AddRel("KNOWS", nodeID, nodeID, graph.Properties{"note": "old note"})
	if err != nil {
		t.Fatal(err)
	}
	relationship := g.Rel(relID)

	tracker := NewEntityPropertyWriteTracker()
	tracker.Record("NODE", node, "email")
	tracker.Record("RELATIONSHIP", relationship, "note")
	tracker.Record("RELATIONSHIP", node, "wrongKind")
	tracker.Record("NODE", relationship, "wrongKind")
	tracker.Record("OTHER", node, "unknownKind")
	tracker.Record("NODE", "not an entity", "wrongType")
	tracker.Record("NODE", node, "")

	filterWrittenOnly := EntityPropertyAccessFilter(func(kind string, entity any, property string, _ *graph.Graph) (bool, error) {
		return tracker.WasWritten(kind, entity, property), nil
	})
	ctx := NewEvalCtx(g, Params{
		EntityPropertyAccessFilterParam: filterWrittenOnly,
		EntityPropertyWriteTrackerParam: tracker,
	})
	for _, test := range []struct {
		name     string
		entity   any
		property string
		want     bool
	}{
		{name: "node property written by this query", entity: node, property: "email", want: true},
		{name: "relationship property written by this query", entity: relationship, property: "note", want: true},
		{name: "unwritten property on a written entity", entity: node, property: "name"},
		{name: "written property on another entity", entity: relationship, property: "email"},
		{name: "wrong entity kind", entity: node, property: "wrongKind"},
		{name: "relationship checked as node", entity: relationship, property: "wrongKind"},
		{name: "unknown entity kind", entity: node, property: "unknownKind"},
		{name: "non-graph value", entity: "text", property: "email", want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := propertyVisible(ctx, test.entity, test.property)
			if err != nil || got != test.want {
				t.Fatalf("propertyVisible(%T, %q) = %t, %v; want %t", test.entity, test.property, got, err, test.want)
			}
		})
	}

	var nilTracker *EntityPropertyWriteTracker
	nilTracker.Record("NODE", node, "email")
	if nilTracker.WasWritten("NODE", node, "email") {
		t.Fatal("nil write tracker reported a recorded property")
	}
	if tracker.WasWritten("NODE", relationship, "note") || tracker.WasWritten("OTHER", node, "email") {
		t.Fatal("write tracker matched the wrong entity kind")
	}
	if tracker.WasWritten("NODE", "not an entity", "email") {
		t.Fatal("write tracker matched a non-graph value")
	}
	var zeroValueTracker EntityPropertyWriteTracker
	zeroValueTracker.Record("NODE", node, "initialized")
	if !zeroValueTracker.WasWritten("NODE", node, "initialized") {
		t.Fatal("zero-value write tracker did not initialize itself")
	}

	query, err := Parse(`MATCH (n:Person) SET n.queryEmail = 'updated' RETURN n.queryEmail`)
	if err != nil {
		t.Fatal(err)
	}
	result, err := ExecParams(g, query, Params{EntityPropertyWriteTrackerParam: tracker})
	if err != nil {
		t.Fatalf("execute SET with write tracker: %v", err)
	}
	if len(result.Rows) != 1 || result.Rows[0][0] != "updated" || !tracker.WasWritten("NODE", node, "queryEmail") {
		t.Fatalf("SET result/tracker = %#v / %t", result.Rows, tracker.WasWritten("NODE", node, "queryEmail"))
	}
}
