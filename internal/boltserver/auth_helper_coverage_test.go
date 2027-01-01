package boltserver

import (
	"bufio"
	"bytes"
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestQueryOutputEntitySelectorsTracksLetAliasesAcrossUnion(t *testing.T) {
	query, err := cypher.Parse(`CYPHER 25 MATCH (p:Person) LET author = p RETURN author UNION MATCH (p:Pet) LET author = p RETURN author NEXT RETURN author.name`)
	if err != nil {
		t.Fatalf("parse union with NEXT: %v", err)
	}
	if query.NextQuery == nil {
		t.Fatal("UNION NEXT continuation was not retained on the root query")
	}
	want := map[string][]privilegeRequirement{
		"author": {
			{EntityKind: "NODE", Element: "Person"},
			{EntityKind: "NODE", Element: "Pet"},
		},
	}
	if got := queryOutputEntitySelectors(query, nil); !reflect.DeepEqual(got, want) {
		t.Fatalf("union output entity selectors = %#v, want %#v", got, want)
	}
}

func TestPrivilegeListMembershipGuardWalksNestedExpressions(t *testing.T) {
	membership := cypher.BinExpr{
		Op: "IN",
		L:  cypher.LitExpr{Val: int64(1)},
		R:  cypher.PropExpr{Target: cypher.VarExpr{Name: "n"}, Key: "regions"},
	}
	pattern := cypher.Pattern{Elements: []cypher.PatternElem{cypher.NodeElem{Where: membership}}}
	tests := []struct {
		name string
		expr cypher.Expr
	}{
		{name: "binary", expr: membership},
		{name: "unary", expr: cypher.UnExpr{Op: "NOT", X: membership}},
		{name: "function", expr: cypher.CallExpr{Name: "coalesce", Args: []cypher.Expr{membership}}},
		{name: "property target", expr: cypher.PropExpr{Target: membership, Key: "value"}},
		{name: "index", expr: cypher.IndexExpr{Target: cypher.ListExpr{}, Index: membership}},
		{name: "slice", expr: cypher.SliceExpr{Target: cypher.ListExpr{}, To: membership}},
		{name: "list literal", expr: cypher.ListExpr{Elems: []cypher.Expr{membership}}},
		{name: "map literal", expr: cypher.MapExpr{Keys: []string{"value"}, Vals: []cypher.Expr{membership}}},
		{name: "map projection", expr: cypher.MapProjectionExpr{Source: cypher.VarExpr{Name: "n"}, Entries: []cypher.MapProjectionEntry{{Expr: membership}}}},
		{name: "list comprehension", expr: cypher.ListCompExpr{In: cypher.ListExpr{}, Result: membership}},
		{name: "map comprehension", expr: cypher.MapCompExpr{In: cypher.MapExpr{}, Value: membership}},
		{name: "pattern comprehension", expr: cypher.PatternCompExpr{Pattern: pattern}},
		{name: "case", expr: cypher.CaseExpr{Whens: []cypher.CaseWhen{{Then: membership}}}},
		{name: "exists", expr: cypher.ExistsExpr{Arg: membership}},
		{name: "predicate call", expr: cypher.PredCallExpr{List: cypher.ListExpr{}, Where: membership}},
		{name: "expression subquery", expr: cypher.SubqueryExpr{Clauses: []cypher.Clause{cypher.WhereClause{Expr: membership}}}},
		{name: "reduce", expr: cypher.ReduceExpr{List: cypher.ListExpr{}, Body: membership}},
		{name: "allReduce", expr: cypher.AllReduceExpr{List: cypher.ListExpr{}, Predicate: membership}},
		{name: "labeled", expr: cypher.LabeledExpr{Value: membership}},
		{name: "type predicate", expr: cypher.TypePredicate{Value: membership}},
		{name: "pattern predicate", expr: cypher.PatternExpr{Pattern: pattern}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			query := &cypher.Query{Clauses: []cypher.Clause{cypher.ReturnClause{Projection: cypher.Projection{
				Items: []cypher.ReturnItem{{Expr: test.expr}},
			}}}}
			if privilegePredicateListMembershipApplies(query, map[string]any{"n": &graph.Node{Props: map[string]any{"regions": "scalar"}}}) {
				t.Fatal("nested IN on a scalar entity property was accepted")
			}
			if privilegePredicateListMembershipApplies(query, map[string]any{"n": &graph.Node{Props: map[string]any{"regions": []any{int64(1)}}}}) != true {
				t.Fatal("nested IN on a list entity property was rejected")
			}
		})
	}
}

func TestPrivilegeListMembershipGuardWalksClauseExpressions(t *testing.T) {
	membership := cypher.BinExpr{
		Op: "IN",
		L:  cypher.LitExpr{Val: int64(1)},
		R:  cypher.PropExpr{Target: cypher.VarExpr{Name: "n"}, Key: "regions"},
	}
	pattern := cypher.Pattern{Elements: []cypher.PatternElem{
		cypher.NodeElem{Where: membership, Props: map[string]cypher.Expr{"x": membership}, DynamicLabels: []cypher.Expr{membership}, LabelExpr: &cypher.LabelExpr{Op: "dynamic", Dynamic: membership}},
		cypher.RelElem{Where: membership, Props: map[string]cypher.Expr{"x": membership}, DynamicTypes: []cypher.Expr{membership}},
	}, Prefix: &cypher.Pattern{Where: membership}, Quantified: &cypher.QuantifiedPattern{
		Pattern: cypher.Pattern{Where: membership}, Where: membership,
	}}
	setItem := cypher.SetItem{Target: membership, DynamicKey: membership, Value: membership, DynamicLabels: []cypher.Expr{membership}}
	clauses := []struct {
		name   string
		clause cypher.Clause
	}{
		{name: "match", clause: cypher.MatchClause{Patterns: []cypher.Pattern{pattern}, Where: membership, QuantifiedPruneWhere: membership, Search: &cypher.SearchClause{Query: membership, Where: membership, Analyzer: membership, Skip: membership, Limit: membership}}},
		{name: "return", clause: cypher.ReturnClause{Projection: cypher.Projection{Items: []cypher.ReturnItem{{Expr: membership}}, GroupBy: []cypher.Expr{membership}, Order: &cypher.OrderClause{Items: []cypher.OrderItem{{Expr: membership}}}, Skip: membership, Limit: membership, Where: membership}}},
		{name: "with", clause: cypher.WithClause{Projection: cypher.Projection{Items: []cypher.ReturnItem{{Expr: membership}}, GroupBy: []cypher.Expr{membership}, Order: &cypher.OrderClause{Items: []cypher.OrderItem{{Expr: membership}}}, Skip: membership, Limit: membership, Where: membership}}},
		{name: "where", clause: cypher.WhereClause{Expr: membership}},
		{name: "create", clause: cypher.CreateClause{Patterns: []cypher.Pattern{pattern}}},
		{name: "merge", clause: cypher.MergeClause{Pattern: pattern, OnMatch: []cypher.SetItem{setItem}, OnCreate: []cypher.SetItem{setItem}}},
		{name: "set", clause: cypher.SetClause{Items: []cypher.SetItem{setItem}}},
		{name: "remove", clause: cypher.RemoveClause{Items: []cypher.RemoveItem{{Target: membership, DynamicLabels: []cypher.Expr{membership}}}}},
		{name: "delete", clause: cypher.DeleteClause{Items: []cypher.Expr{membership}}},
		{name: "unwind", clause: cypher.UnwindClause{Expr: membership}},
		{name: "use", clause: cypher.UseClause{Graph: membership}},
		{name: "load csv", clause: cypher.LoadCSVClause{URL: membership, FieldTerminator: membership}},
		{name: "let", clause: cypher.LetClause{Items: []cypher.ReturnItem{{Expr: membership}}}},
		{name: "for", clause: cypher.ForClause{List: membership}},
		{name: "filter", clause: cypher.FilterClause{Expr: membership}},
		{name: "foreach", clause: cypher.ForeachClause{List: membership, Updates: []cypher.Clause{cypher.WhereClause{Expr: membership}}}},
		{name: "call", clause: cypher.CallClause{Args: []cypher.Expr{membership}}},
		{name: "subquery", clause: cypher.SubqueryClause{BatchSize: membership, Concurrency: membership, RetryFor: membership, DisjointBy: []cypher.Expr{membership}, Clauses: []cypher.Clause{cypher.WhereClause{Expr: membership}}}},
		{name: "conditional", clause: cypher.ConditionalClause{Branches: []cypher.ConditionalBranch{{Condition: membership, Query: &cypher.Query{Clauses: []cypher.Clause{cypher.WhereClause{Expr: membership}}}}}, Else: &cypher.Query{Clauses: []cypher.Clause{cypher.WhereClause{Expr: membership}}}}},
	}
	for _, test := range clauses {
		t.Run(test.name, func(t *testing.T) {
			query := &cypher.Query{Clauses: []cypher.Clause{test.clause}}
			if privilegePredicateListMembershipApplies(query, map[string]any{"n": &graph.Node{Props: map[string]any{"regions": "scalar"}}}) {
				t.Fatal("nested IN on a scalar entity property was accepted")
			}
			if !privilegePredicateListMembershipApplies(query, map[string]any{"n": &graph.Node{Props: map[string]any{"regions": []any{int64(1)}}}}) {
				t.Fatal("nested IN on a list entity property was rejected")
			}
		})
	}
}

func TestAuthorizationHelperEdgeCases(t *testing.T) {
	for _, tc := range []struct {
		selector, database string
		want               bool
	}{
		{selector: "neo4j", database: "neo4j", want: true},
		{selector: "HOME", database: "neo4j", want: true},
		{selector: "HOME", database: "other", want: false},
		{selector: "neo4j,analytics", database: "analytics", want: true},
		{selector: "neo4j", database: "analytics", want: false},
	} {
		if got := privilegeGraphCovers(tc.selector, tc.database); got != tc.want {
			t.Errorf("privilegeGraphCovers(%q, %q) = %v, want %v", tc.selector, tc.database, got, tc.want)
		}
	}
}

func TestSendIgnoredEncodesMessage(t *testing.T) {
	server := &Server{}
	var output bytes.Buffer
	server.sendIgnored(bufio.NewWriter(&output))
	if output.Len() == 0 {
		t.Fatal("sendIgnored emitted no Bolt message")
	}
}

func TestPrivilegeStringList(t *testing.T) {
	stringValues := []string{"server-a", "server-b"}
	if got := privilegeStringList(stringValues); !reflect.DeepEqual(got, stringValues) {
		t.Fatalf("privilegeStringList([]string) = %#v", got)
	}
	got := privilegeStringList([]any{"reader", 42, "writer"})
	if !reflect.DeepEqual(got, []string{"reader", "writer"}) {
		t.Fatalf("privilegeStringList([]any) = %#v", got)
	}
	if got := privilegeStringList("reader"); got != nil {
		t.Fatalf("privilegeStringList(string) = %#v, want nil", got)
	}
}

func TestEntityAccessFilterDefensiveAndFallbackBranches(t *testing.T) {
	g := graph.New()
	person, err := g.AddNode([]string{"Person"}, graph.Properties{"active": true})
	if err != nil {
		t.Fatal(err)
	}
	other, err := g.AddNode([]string{"Other"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	end, err := g.AddNode([]string{"Person"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	relationshipID, err := g.AddRel("KNOWS", person, end, nil)
	if err != nil {
		t.Fatal(err)
	}
	otherRelationshipID, err := g.AddRel("KNOWS", other, end, nil)
	if err != nil {
		t.Fatal(err)
	}

	filterFor := func(privileges ...Privilege) (cypher.EntityAccessFilter, error) {
		server := &Server{rolePrivileges: map[string][]Privilege{"custom": privileges}}
		filter, _, err := accessFiltersOf(server, &connState{principal: "alice", roles: []string{"custom"}}, nil)
		return filter, err
	}
	assertFilter := func(t testing.TB, name, kind string, filter cypher.EntityAccessFilter, entity any, want bool, wantErr bool) {
		t.Helper()
		allowed, err := filter(kind, entity, g)
		if (err != nil) != wantErr || !wantErr && allowed != want {
			t.Fatalf("%s: filter returned allowed=%t err=%v; want allowed=%t err=%t", name, allowed, err, want, wantErr)
		}
	}

	t.Run("unconditional traversal grant is used outside scoped rules", func(t *testing.T) {
		filter, err := filterFor(
			Privilege{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "neo4j"},
			Privilege{Effect: "DENY", Scope: "GRAPH", Action: "TRAVERSE", Graph: "neo4j", EntityKind: "NODE", Elements: []string{"Person"}, PredicateVariable: "n", Predicate: "n.active = false"},
		)
		if err != nil || filter == nil {
			t.Fatalf("entityAccessFilter = %v, err=%v", filter, err)
		}
		assertFilter(t, "unmatched Other label", "NODE", filter, g.Node(other), true, false)
		assertFilter(t, "matched Person with false deny predicate", "NODE", filter, g.Node(person), true, false)
		if allowed, err := filter("NODE", "not an entity", g); err != nil || !allowed {
			t.Fatalf("non-entity value allowed=%t err=%v", allowed, err)
		}
	})

	t.Run("endpoint node selector", func(t *testing.T) {
		filter, err := filterFor(Privilege{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "neo4j", EntityKind: "RELATIONSHIP", Elements: []string{"KNOWS"}, StartVariable: "a", StartLabels: []string{"Person"}, EndVariable: "b", EndLabels: []string{"Person"}, PatternDirection: "->"})
		if err != nil || filter == nil {
			t.Fatalf("entityAccessFilter = %v, err=%v", filter, err)
		}
		assertFilter(t, "endpoint node", "NODE", filter, g.Node(person), true, false)
		assertFilter(t, "unrelated node", "NODE", filter, g.Node(other), false, false)
		assertFilter(t, "relationship with endpoint labels", "RELATIONSHIP", filter, g.Rel(relationshipID), true, false)
		assertFilter(t, "relationship with mismatched endpoints", "RELATIONSHIP", filter, g.Rel(otherRelationshipID), false, false)
	})

	t.Run("path selector", func(t *testing.T) {
		filter, err := filterFor(Privilege{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "neo4j", EntityKind: "ELEMENT", Elements: []string{"*"}, PathPattern: "(n:Person)", PathBindings: []PrivilegePathBinding{{Name: "n", Kind: "NODE"}}})
		if err != nil || filter == nil {
			t.Fatalf("entityAccessFilter = %v, err=%v", filter, err)
		}
		assertFilter(t, "path-bound Person", "NODE", filter, g.Node(person), true, false)
		assertFilter(t, "path-unbound Other", "NODE", filter, g.Node(other), false, false)
	})

	for _, test := range []struct {
		name      string
		privilege Privilege
	}{
		{name: "invalid stored predicate", privilege: Privilege{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "neo4j", EntityKind: "NODE", Elements: []string{"Person"}, Predicate: "("}},
		{name: "invalid stored pattern properties", privilege: Privilege{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "neo4j", EntityKind: "NODE", Elements: []string{"Person"}, PatternProperties: "value: ("}},
		{name: "path missing bindings", privilege: Privilege{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "neo4j", PathPattern: "(n:Person)"}},
		{name: "path binding mismatch", privilege: Privilege{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "neo4j", PathPattern: "(n:Person)", PathBindings: []PrivilegePathBinding{{Name: "wrong", Kind: "NODE"}}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if filter, err := filterFor(test.privilege); err == nil || filter != nil {
				t.Fatalf("entityAccessFilter = %v, err=%v; want stored-catalog error", filter, err)
			}
		})
	}

	t.Run("predicate and pattern evaluation errors", func(t *testing.T) {
		predicateFilter, err := filterFor(Privilege{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "neo4j", EntityKind: "NODE", Elements: []string{"Person"}, PredicateVariable: "n", Predicate: "missingFunction(n)"})
		if err != nil {
			t.Fatal(err)
		}
		assertFilter(t, "predicate execution", "NODE", predicateFilter, g.Node(person), false, true)

		propertyFilter, err := filterFor(Privilege{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "neo4j", EntityKind: "NODE", Elements: []string{"Person"}, PredicateVariable: "n", PatternProperties: "value: missingFunction(n)"})
		if err != nil {
			t.Fatal(err)
		}
		assertFilter(t, "pattern property execution", "NODE", propertyFilter, g.Node(person), false, true)

		pathFilter, err := filterFor(Privilege{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "neo4j", EntityKind: "ELEMENT", Elements: []string{"*"}, PathPattern: "(n:Person)", PathBindings: []PrivilegePathBinding{{Name: "n", Kind: "NODE"}}, Predicate: "missingFunction(n)"})
		if err != nil {
			t.Fatal(err)
		}
		assertFilter(t, "path predicate execution", "NODE", pathFilter, g.Node(person), false, true)
	})

	t.Run("empty property selector result does not grant", func(t *testing.T) {
		filter, err := filterFor(Privilege{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "neo4j", EntityKind: "NODE", Elements: []string{"Person"}, PatternProperties: " "})
		if err != nil {
			t.Fatal(err)
		}
		assertFilter(t, "empty selectors", "NODE", filter, g.Node(person), false, false)
	})
}
