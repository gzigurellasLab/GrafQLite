package boltserver

import (
	"bufio"
	"bytes"
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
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
		roles []string
		want  bool
	}{
		{roles: []string{"admin"}, want: true},
		{roles: []string{"ARCHITECT"}, want: true},
		{roles: []string{"editor", "reader"}, want: false},
	} {
		if got := hasSchemaManagementRole(&connState{roles: tc.roles}); got != tc.want {
			t.Errorf("hasSchemaManagementRole(%v) = %v, want %v", tc.roles, got, tc.want)
		}
	}

	params := cypher.Params{"label": "Person", "labels": []any{"Person", "Employee"}}
	if value, ok := dynamicTokenParam(cypher.VarExpr{Name: "label"}, params); !ok || value != "Person" {
		t.Errorf("dynamicTokenParam(variable) = %#v, %v", value, ok)
	}
	for _, expression := range []cypher.Expr{cypher.LitExpr{Val: "Person"}, cypher.VarExpr{Name: "missing"}} {
		if value, ok := dynamicTokenParam(expression, params); ok || value != nil {
			t.Errorf("dynamicTokenParam(%T) = %#v, %v", expression, value, ok)
		}
	}
	if value, ok := dynamicTokenParam(cypher.VarExpr{Name: "label"}, nil); ok || value != nil {
		t.Errorf("dynamicTokenParam(nil params) = %#v, %v", value, ok)
	}

	for _, tc := range []struct {
		value any
		want  bool
	}{
		{value: "Person", want: true},
		{value: []string{"Person", "Employee"}, want: true},
		{value: []any{"Person", "Employee"}, want: true},
		{value: []string{}, want: false},
		{value: []any{"Person", 42}, want: false},
		{value: "Missing", want: false},
		{value: 42, want: false},
	} {
		if got := allKnownSchemaTokens(tc.value, []string{"Person", "Employee"}); got != tc.want {
			t.Errorf("allKnownSchemaTokens(%#v) = %v, want %v", tc.value, got, tc.want)
		}
	}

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

func TestHasGraphReadGrantScopedQueryEligibility(t *testing.T) {
	requirements := []privilegeRequirement{{Scope: "GRAPH", Action: "TRAVERSE", EntityKind: "RELATIONSHIP", Element: "KNOWS"}}
	tests := []struct {
		name         string
		graph        string
		requirements []privilegeRequirement
		principal    *connState
		users        map[string]User
		privileges   map[string][]Privilege
		want         bool
	}{
		{name: "nil principal", want: false},
		{name: "no graph grant", principal: &connState{principal: "alice", roles: []string{"custom"}}, privileges: map[string][]Privilege{}, want: false},
		{name: "property read is not traversal", principal: &connState{principal: "alice", roles: []string{"custom"}}, privileges: map[string][]Privilege{"custom": {{Effect: "GRANT", Scope: "GRAPH", Action: "READ", Graph: "neo4j", Properties: []string{"name"}}}}, want: false},
		{name: "unconditional traversal is checked by requirements", principal: &connState{principal: "alice", roles: []string{"custom"}}, privileges: map[string][]Privilege{"custom": {{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "neo4j"}}}, want: false},
		{name: "predicate traversal permits partial rows", principal: &connState{principal: "alice", roles: []string{"custom"}}, privileges: map[string][]Privilege{"custom": {{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "neo4j", Predicate: "n.active = true"}}}, want: true},
		{name: "exact relationship-type traversal selector permits path query", principal: &connState{principal: "alice", roles: []string{"custom"}}, privileges: map[string][]Privilege{"custom": {{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "neo4j", EntityKind: "RELATIONSHIP", Elements: []string{"KNOWS"}}}}, want: true},
		{name: "node traversal and matching property read on plural graph permit scoped query", requirements: []privilegeRequirement{{Scope: "GRAPH", Action: "TRAVERSE", EntityKind: "NODE", Element: "Person"}, {Scope: "GRAPH", Action: "READ", EntityKind: "NODE", Element: "Person", Property: "name"}}, principal: &connState{principal: "alice", roles: []string{"custom"}}, privileges: map[string][]Privilege{"custom": {{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "neo4j, system", EntityKind: "NODE", Elements: []string{"Person"}}, {Effect: "GRANT", Scope: "GRAPH", Action: "READ", Graph: "neo4j, system", EntityKind: "NODE", Elements: []string{"Person"}, Properties: []string{"name"}}}}, want: true},
		{name: "unlisted plural-graph label defers to hidden-row filter", requirements: []privilegeRequirement{{Scope: "GRAPH", Action: "TRAVERSE", EntityKind: "NODE", Element: "Other"}, {Scope: "GRAPH", Action: "READ", EntityKind: "NODE", Element: "Other", Property: "name"}}, principal: &connState{principal: "alice", roles: []string{"custom"}}, privileges: map[string][]Privilege{"custom": {{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "neo4j, system", EntityKind: "NODE", Elements: []string{"Person"}}, {Effect: "GRANT", Scope: "GRAPH", Action: "READ", Graph: "neo4j, system", EntityKind: "NODE", Elements: []string{"Person"}, Properties: []string{"name"}}}}, want: true},
		{name: "node traversal permits property masks at evaluation", requirements: []privilegeRequirement{{Scope: "GRAPH", Action: "TRAVERSE", EntityKind: "NODE", Element: "Person"}, {Scope: "GRAPH", Action: "READ", EntityKind: "NODE", Element: "Person", Property: "name"}}, principal: &connState{principal: "alice", roles: []string{"custom"}}, privileges: map[string][]Privilege{"custom": {{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "neo4j", EntityKind: "NODE", Elements: []string{"Person"}}}}, want: true},
		{name: "relationship traversal permits property masks at evaluation", requirements: []privilegeRequirement{{Scope: "GRAPH", Action: "TRAVERSE", EntityKind: "RELATIONSHIP", Element: "KNOWS"}, {Scope: "GRAPH", Action: "READ", EntityKind: "RELATIONSHIP", Element: "KNOWS", Property: "secret"}}, principal: &connState{principal: "alice", roles: []string{"custom"}}, privileges: map[string][]Privilege{"custom": {{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "neo4j", EntityKind: "RELATIONSHIP", Elements: []string{"KNOWS"}}}}, want: true},
		{name: "path traversal permits partial rows", principal: &connState{principal: "alice", roles: []string{"custom"}}, privileges: map[string][]Privilege{"custom": {{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "neo4j", PathPattern: "(a)-[r:KNOWS]->(b)"}}}, want: true},
		{name: "endpoint traversal permits partial rows", principal: &connState{principal: "alice", roles: []string{"custom"}}, privileges: map[string][]Privilege{"custom": {{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "neo4j", EntityKind: "RELATIONSHIP", Elements: []string{"KNOWS"}, StartVariable: "a", StartLabels: []string{"Person"}, EndVariable: "b", EndLabels: []string{"Company"}}}}, want: true},
		{name: "case-distinct element selector permits hidden-row filtering", requirements: []privilegeRequirement{{Scope: "GRAPH", Action: "TRAVERSE", EntityKind: "NODE", Element: "caselabel"}}, principal: &connState{principal: "alice", roles: []string{"custom"}}, privileges: map[string][]Privilege{"custom": {{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "neo4j", EntityKind: "NODE", Elements: []string{"CaseLabel"}}}}, want: true},
		{name: "nonmatching endpoint selector defers to entity filtering", principal: &connState{principal: "alice", roles: []string{"custom"}}, privileges: map[string][]Privilege{"custom": {{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "neo4j", EntityKind: "RELATIONSHIP", Elements: []string{"LIKES"}, StartVariable: "a", StartLabels: []string{"Person"}}}}, want: true},
		{name: "deny is not a grant", principal: &connState{principal: "alice", roles: []string{"custom"}}, privileges: map[string][]Privilege{"custom": {{Effect: "DENY", Scope: "GRAPH", Action: "TRAVERSE", Graph: "neo4j", Predicate: "n.active = true"}}}, want: false},
		{name: "grant on another graph", principal: &connState{principal: "alice", roles: []string{"custom"}}, privileges: map[string][]Privilege{"custom": {{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "other", Predicate: "n.active = true"}}}, want: false},
		{name: "home graph selector", graph: "analytics", principal: &connState{principal: "alice", roles: []string{"custom"}}, users: map[string]User{"alice": {HomeDatabase: "analytics"}}, privileges: map[string][]Privilege{"custom": {{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "HOME", Predicate: "n.active = true"}}}, want: true},
		{name: "public role grant", principal: &connState{principal: "alice", roles: []string{"custom"}}, privileges: map[string][]Privilege{"public": {{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "neo4j", Predicate: "n.active = true"}}}, want: true},
		{name: "explicit public role is not duplicated", principal: &connState{principal: "alice", roles: []string{"public"}}, privileges: map[string][]Privilege{"public": {{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "neo4j", Predicate: "n.active = true"}}}, want: true},
		{name: "builtin role grants are combined with configured privileges", principal: &connState{principal: "alice", roles: []string{"reader"}}, privileges: map[string][]Privilege{"reader": {{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "neo4j", Predicate: "n.active = true"}}}, want: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := &Server{users: test.users, rolePrivileges: test.privileges}
			graphName := test.graph
			if graphName == "" {
				graphName = "neo4j"
			}
			required := test.requirements
			if required == nil {
				required = requirements
			}
			if got := server.hasGraphReadGrant(test.principal, graphName, required); got != test.want {
				t.Fatalf("hasGraphReadGrant() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestHasGraphReadGrantUsesManagedDefaultAndCanonicalNames(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.CreateAlias("gql-alias", "neo4j"); err != nil {
		t.Fatal(err)
	}
	server := &Server{
		manager:        manager,
		users:          map[string]User{},
		rolePrivileges: map[string][]Privilege{"custom": {{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "HOME", Predicate: "n.active = true"}}},
	}
	requester := &connState{principal: "alice", roles: []string{"custom"}}
	if !server.hasGraphReadGrant(requester, "gql-alias", nil) {
		t.Fatal("HOME-scoped conditional grant did not resolve through the manager's default and alias")
	}
}

func TestPrivilegeHasEntityAccessScope(t *testing.T) {
	tests := []struct {
		name      string
		privilege Privilege
		want      bool
	}{
		{name: "unscoped graph grant"},
		{name: "entity kind", privilege: Privilege{EntityKind: "NODE"}, want: true},
		{name: "label or type selector", privilege: Privilege{Elements: []string{"Person"}}, want: true},
		{name: "property selector", privilege: Privilege{Properties: []string{"name"}}, want: true},
		{name: "predicate selector", privilege: Privilege{Predicate: "n.visible = true"}, want: true},
		{name: "endpoint selector", privilege: Privilege{StartLabels: []string{"Person"}}, want: true},
		{name: "path selector", privilege: Privilege{PathPattern: "(a)-[r:KNOWS]->(b)"}, want: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := privilegeHasEntityAccessScope(test.privilege); got != test.want {
				t.Fatalf("privilegeHasEntityAccessScope(%#v) = %t, want %t", test.privilege, got, test.want)
			}
		})
	}
}

func TestFindRolePrivilegeReturnsCopyAndSendIgnoredEncodesMessage(t *testing.T) {
	server := &Server{rolePrivileges: map[string][]Privilege{
		"reader": {{Effect: "GRANT", Action: "SHOW DATABASE", Scope: "DBMS"}},
	}}
	want := privilegeCommand("reader", server.rolePrivileges["reader"][0])
	privilege := server.findRolePrivilege("READER", want)
	if privilege == nil || privilege.Action != "SHOW DATABASE" {
		t.Fatalf("findRolePrivilege = %#v", privilege)
	}
	privilege.Action = "MUTATED"
	if server.rolePrivileges["reader"][0].Action != "SHOW DATABASE" {
		t.Fatal("findRolePrivilege returned a pointer into the live role catalog")
	}
	if server.findRolePrivilege("reader", "missing") != nil {
		t.Fatal("findRolePrivilege found a non-matching command")
	}

	var output bytes.Buffer
	server.sendIgnored(bufio.NewWriter(&output))
	if output.Len() == 0 {
		t.Fatal("sendIgnored emitted no Bolt message")
	}
}

func TestPrivilegeAndTopologySelectorConversions(t *testing.T) {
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

	for _, tc := range []struct {
		value any
		want  []string
		ok    bool
	}{
		{value: []string{"server-a", "server-b"}, want: []string{"server-a", "server-b"}, ok: true},
		{value: []any{"server-a", "server-b"}, want: []string{"server-a", "server-b"}, ok: true},
		{value: []any{"server-a", 7}, ok: false},
		{value: []string{"server-a", " "}, ok: false},
		{value: "server-a", ok: false},
	} {
		got, ok := topologyServerSelectors(tc.value)
		if ok != tc.ok || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("topologyServerSelectors(%#v) = %#v, %v; want %#v, %v", tc.value, got, ok, tc.want, tc.ok)
		}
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
		return server.entityAccessFilter(&connState{principal: "alice", roles: []string{"custom"}}, "neo4j", nil)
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
