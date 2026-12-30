package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestWriteTokensExcludesMatchAndCollectsWrites(t *testing.T) {
	q, err := Parse(`MATCH (n:Existing)-[:KNOWS]->() CREATE (n:New {name: "x", age: 1})-[:LIKES {since: 2024}]->(:Other) SET n:Marked, n.score = 1`)
	if err != nil {
		t.Fatal(err)
	}
	tokens := WriteTokens(q)
	for _, want := range []string{"New", "Other", "Marked"} {
		if !containsWriteToken(tokens.Labels, want) {
			t.Fatalf("labels = %v, missing %q", tokens.Labels, want)
		}
	}
	for _, want := range []string{"LIKES"} {
		if !containsWriteToken(tokens.Types, want) {
			t.Fatalf("types = %v, missing %q", tokens.Types, want)
		}
	}
	for _, want := range []string{"name", "age", "since", "score"} {
		if !containsWriteToken(tokens.Properties, want) {
			t.Fatalf("properties = %v, missing %q", tokens.Properties, want)
		}
	}
	if containsWriteToken(tokens.Labels, "Existing") || containsWriteToken(tokens.Types, "KNOWS") {
		t.Fatalf("MATCH tokens leaked into write tokens: %#v", tokens)
	}
}

func TestWriteTokensRejectsDynamicPropertyKey(t *testing.T) {
	q := &Query{Clauses: []Clause{SetClause{Items: []SetItem{{Kind: SetProp, Target: IndexExpr{}, Value: LitExpr{Val: int64(1)}}}}}}
	if !WriteTokens(q).DynamicPropertyKey {
		t.Fatal("dynamic property key was not marked conservatively")
	}
}

func TestWriteTokensCoversDynamicSetAndNilQuery(t *testing.T) {
	if got := WriteTokens(nil); got.DynamicPropertyKey || got.DynamicLabelOrType || len(got.Labels) != 0 {
		t.Fatalf("nil query produced write tokens: %#v", got)
	}

	q, err := Parse(`WITH $label AS label, $props AS props MATCH (n:Existing) SET n:$(label), n += props`)
	if err != nil {
		t.Fatal(err)
	}
	tokens := WriteTokens(q)
	if !tokens.DynamicLabelOrType || len(tokens.DynamicLabelExpressions) != 1 {
		t.Fatalf("dynamic SET label tokens = %#v", tokens)
	}
	if !tokens.DynamicPropertyKey {
		t.Fatal("parameter map merge was not conservatively marked as dynamic")
	}
}

func TestWriteTokensDeduplicatesAndSkipsEmptyTokens(t *testing.T) {
	q := &Query{Clauses: []Clause{CreateClause{Patterns: []Pattern{{Elements: []PatternElem{
		NodeElem{Labels: []string{"A", "A", ""}, Props: map[string]Expr{"p": LitExpr{Val: int64(1)}}},
		RelElem{Types: []string{"R", "R", ""}},
	}}}}}}
	tokens := WriteTokens(q)
	if len(tokens.Labels) != 1 || tokens.Labels[0] != "A" {
		t.Fatalf("deduplicated labels = %#v", tokens.Labels)
	}
	if len(tokens.Types) != 1 || tokens.Types[0] != "R" {
		t.Fatalf("deduplicated types = %#v", tokens.Types)
	}
}

func TestPropertiesForSetAllCopiesEntityProperties(t *testing.T) {
	node := &graph.Node{Props: graph.Properties{"name": "Alice"}}
	rel := &graph.Relationship{Props: graph.Properties{"since": int64(2024)}}
	for name, value := range map[string]any{"node": node, "relationship": rel} {
		props, err := copiedProperties(value)
		if err != nil || len(props) != 1 {
			t.Fatalf("%s properties = %#v, err=%v", name, props, err)
		}
	}
	if _, err := copiedProperties(int64(1)); err == nil {
		t.Fatal("scalar unexpectedly accepted as SET-all property map")
	}
}

func TestWriteTokensRejectsDynamicLabelAndType(t *testing.T) {
	q, err := Parse(`WITH $label AS label, $typ AS typ CREATE (n:$(label))-[:$(typ)]->(:Existing)`)
	if err != nil {
		t.Fatal(err)
	}
	if !WriteTokens(q).DynamicLabelOrType {
		t.Fatalf("dynamic label/type was not marked: %#v", WriteTokens(q))
	}
}

func TestWriteTokensCollectsLabelExpressionTree(t *testing.T) {
	q, err := Parse(`WITH $label AS label CREATE (n:A&!B|$(label))`)
	if err != nil {
		t.Fatal(err)
	}
	tokens := WriteTokens(q)
	for _, want := range []string{"A", "B"} {
		if !containsWriteToken(tokens.Labels, want) {
			t.Fatalf("label-expression tokens = %#v, missing %q", tokens, want)
		}
	}
	if !tokens.DynamicLabelOrType || len(tokens.DynamicLabelExpressions) != 1 {
		t.Fatalf("dynamic label-expression token = %#v", tokens)
	}
}

func TestWriteTokensCoversNestedWritesAndUnion(t *testing.T) {
	pattern := Pattern{Elements: []PatternElem{
		NodeElem{Labels: []string{"A"}, Props: map[string]Expr{"p": LitExpr{Val: int64(1)}}},
		RelElem{Types: []string{"R"}, Props: map[string]Expr{"q": LitExpr{Val: int64(2)}}},
		NodeElem{Labels: []string{"B"}},
	}}
	q := &Query{
		Clauses: []Clause{
			MergeClause{Pattern: pattern, OnMatch: []SetItem{
				{Kind: SetProp, Key: "score", Target: VarExpr{Name: "n"}},
				{Kind: SetAllProps, Value: MapExpr{Keys: []string{"all"}}},
			}, OnCreate: []SetItem{{Kind: SetMergeProps, Value: MapExpr{Keys: []string{"merged"}}}}},
			ForeachClause{Updates: []Clause{
				SetClause{Items: []SetItem{{Kind: SetAddLabels, Labels: []string{"Loop"}}}},
				MergeClause{Pattern: pattern, OnCreate: []SetItem{{Kind: SetProp, Key: "nested", Target: VarExpr{Name: "n"}}}},
			}},
			SubqueryClause{Clauses: []Clause{
				CreateClause{Patterns: []Pattern{pattern}},
				SubqueryClause{Clauses: []Clause{SetClause{Items: []SetItem{{Kind: SetProp, Key: "deep", Target: VarExpr{Name: "n"}}}}}},
			}},
		},
		Union: &Query{Clauses: []Clause{SetClause{Items: []SetItem{{Kind: SetProp, Target: IndexExpr{}}}}}},
	}
	tokens := WriteTokens(q)
	for _, want := range []string{"A", "B", "Loop"} {
		if !containsWriteToken(tokens.Labels, want) {
			t.Fatalf("tokens = %#v, missing label %q", tokens, want)
		}
	}
	if !containsWriteToken(tokens.Types, "R") {
		t.Fatalf("tokens = %#v, missing relationship type R", tokens)
	}
	if !tokens.DynamicPropertyKey {
		t.Fatal("nested dynamic property key was not retained")
	}
}

func containsWriteToken(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
