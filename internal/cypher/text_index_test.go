package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestTextIndexProbeAndHintPredicateCoverage(t *testing.T) {
	textPredicate := BinExpr{
		Op: "CONTAINS",
		L:  PropExpr{Target: VarExpr{Name: "n"}, Key: "title"},
		R:  LitExpr{Val: "raph"},
	}
	pattern := Pattern{Elements: []PatternElem{NodeElem{Var: "n", Labels: []string{"Doc"}}}}
	match := MatchClause{Patterns: []Pattern{pattern}, Where: textPredicate}
	if !plannerHintHasTextPredicate(match, "n", []string{"title"}) {
		t.Fatal("single-property CONTAINS predicate was not recognized for a TEXT hint")
	}
	for _, properties := range [][]string{nil, {}, {"title", "summary"}} {
		if plannerHintHasTextPredicate(match, "n", properties) {
			t.Errorf("TEXT hint accepted property list %v", properties)
		}
	}
	if plannerHintHasTextPredicate(MatchClause{Patterns: []Pattern{pattern}, Where: BinExpr{
		Op: "=", L: PropExpr{Target: VarExpr{Name: "n"}, Key: "title"}, R: LitExpr{Val: "raph"},
	}}, "n", []string{"title"}) {
		t.Fatal("equality predicate was recognized as a TEXT-search predicate")
	}

	graphWithIndexes := graph.New()
	catalog := graph.NewIndexCatalog()
	catalog.SetPropertyIndexes([]graph.PropertyIndex{
		{Name: "doc_title_text", Label: "Doc", Property: "title", Type: "TEXT"},
		{Name: "edge_body_text", RelationshipType: "MENTIONS", Property: "body", Type: "TEXT", EntityType: "RELATIONSHIP"},
	})
	graphWithIndexes.SetIndexCatalog(catalog)
	ctx := NewEvalCtx(graphWithIndexes, nil)
	textProbe := IndexRangePredicate{Operator: "CONTAINS", Value: LitExpr{Val: "raph"}}
	if _, _, _, _, ok := nodeSchemaRangeIndexProbeForRow(graphWithIndexes, ctx, nil, NodeElem{Var: "n", Labels: []string{"Doc"}}, map[string]IndexRangePredicate{"title": textProbe}); !ok {
		t.Fatal("node TEXT index candidate probe was not selected")
	}
	if _, _, _, _, ok := relationshipSchemaRangeIndexProbeForRow(graphWithIndexes, ctx, nil, RelElem{Var: "r", Types: []string{"MENTIONS"}}, map[string]IndexRangePredicate{"body": textProbe}); !ok {
		t.Fatal("relationship TEXT index candidate probe was not selected")
	}
	compositeCatalog := graph.NewIndexCatalog()
	compositeCatalog.SetPropertyIndexes([]graph.PropertyIndex{
		{Name: "doc_tenant_title", Label: "Doc", Properties: []string{"tenant", "title"}, Type: "RANGE"},
		{Name: "edge_tenant_body", RelationshipType: "MENTIONS", Properties: []string{"tenant", "body"}, Type: "RANGE", EntityType: "RELATIONSHIP"},
	})
	graphWithIndexes.SetIndexCatalog(compositeCatalog)
	equalities := map[string]Expr{"tenant": LitExpr{Val: "acme"}}
	if _, _, _, _, _, ok := nodeSchemaCompositeRangeIndexProbeForRow(graphWithIndexes, ctx, nil, NodeElem{Var: "n", Labels: []string{"Doc"}}, equalities, nil, map[string]IndexRangePredicate{"title": textProbe}); ok {
		t.Fatal("composite RANGE index incorrectly claimed CONTAINS support")
	}
	textProbe.Operator = "STARTS WITH"
	if _, _, _, _, _, ok := nodeSchemaCompositeRangeIndexProbeForRow(graphWithIndexes, ctx, nil, NodeElem{Var: "n", Labels: []string{"Doc"}}, equalities, nil, map[string]IndexRangePredicate{"title": textProbe}); !ok {
		t.Fatal("composite RANGE index did not accept a string prefix predicate")
	}
	if _, _, _, _, _, ok := relationshipSchemaCompositeRangeIndexProbeForRow(graphWithIndexes, ctx, nil, RelElem{Var: "r", Types: []string{"MENTIONS"}}, equalities, nil, map[string]IndexRangePredicate{"body": {Operator: "ENDS WITH", Value: LitExpr{Val: "graph"}}}); ok {
		t.Fatal("composite relationship RANGE index incorrectly claimed ENDS WITH support")
	}
	graphWithIndexes.SetIndexCatalog(catalog)

	badExpressions := []Expr{
		LitExpr{Val: nil},
		LitExpr{Val: map[string]any{"not": "orderable"}},
		CallExpr{Name: "missing_text_probe_function"},
	}
	for _, expression := range badExpressions {
		predicates := map[string]IndexRangePredicate{"title": {Operator: "CONTAINS", Value: expression}}
		if _, _, _, _, ok := nodeSchemaRangeIndexProbeForRow(graphWithIndexes, ctx, nil, NodeElem{Var: "n", Labels: []string{"Doc"}}, predicates); ok {
			t.Errorf("node probe accepted unsupported value expression %#v", expression)
		}
		relationshipPredicates := map[string]IndexRangePredicate{"body": {Operator: "CONTAINS", Value: expression}}
		if _, _, _, _, ok := relationshipSchemaRangeIndexProbeForRow(graphWithIndexes, ctx, nil, RelElem{Var: "r", Types: []string{"MENTIONS"}}, relationshipPredicates); ok {
			t.Errorf("relationship probe accepted unsupported value expression %#v", expression)
		}
	}
	for _, test := range []struct {
		name    string
		g       *graph.Graph
		node    NodeElem
		preds   map[string]IndexRangePredicate
		rel     RelElem
		relPred map[string]IndexRangePredicate
		wantN   bool
		wantR   bool
	}{
		{name: "no catalog", g: graph.New(), node: NodeElem{Var: "n", Labels: []string{"Doc"}}, preds: map[string]IndexRangePredicate{"title": textProbe}, rel: RelElem{Var: "r", Types: []string{"MENTIONS"}}, relPred: map[string]IndexRangePredicate{"body": textProbe}},
		{name: "dynamic node token", g: graphWithIndexes, node: NodeElem{Var: "n", Labels: []string{"Doc"}, DynamicLabels: []Expr{LitExpr{Val: "Doc"}}}, preds: map[string]IndexRangePredicate{"title": textProbe}, rel: RelElem{Var: "r", Types: []string{"MENTIONS"}}, relPred: map[string]IndexRangePredicate{"body": textProbe}, wantR: true},
		{name: "dynamic relationship type", g: graphWithIndexes, node: NodeElem{Var: "n", Labels: []string{"Doc"}}, preds: map[string]IndexRangePredicate{"title": textProbe}, rel: RelElem{Var: "r", Types: []string{"MENTIONS"}, DynamicTypes: []Expr{LitExpr{Val: "MENTIONS"}}}, relPred: map[string]IndexRangePredicate{"body": textProbe}, wantN: true},
		{name: "pattern property already constrains", g: graphWithIndexes, node: NodeElem{Var: "n", Labels: []string{"Doc"}, Props: map[string]Expr{"title": LitExpr{Val: "Graph"}}}, preds: map[string]IndexRangePredicate{"title": textProbe}, rel: RelElem{Var: "r", Types: []string{"MENTIONS"}, VarLength: true}, relPred: map[string]IndexRangePredicate{"body": textProbe}},
		{name: "unknown index", g: graphWithIndexes, node: NodeElem{Var: "n", Labels: []string{"Unknown"}}, preds: map[string]IndexRangePredicate{"title": textProbe}, rel: RelElem{Var: "r", Types: []string{"UNKNOWN"}}, relPred: map[string]IndexRangePredicate{"body": textProbe}},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := NewEvalCtx(test.g, nil)
			if _, _, _, _, ok := nodeSchemaRangeIndexProbeForRow(test.g, ctx, nil, test.node, test.preds); ok != test.wantN {
				t.Fatalf("node probe accepted=%v, want %v", ok, test.wantN)
			}
			if _, _, _, _, ok := relationshipSchemaRangeIndexProbeForRow(test.g, ctx, nil, test.rel, test.relPred); ok != test.wantR {
				t.Fatalf("relationship probe accepted=%v, want %v", ok, test.wantR)
			}
		})
	}
}
