package boltserver

import (
	"fmt"
	"net"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	neo4j "github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

func TestDeniedGraphReadUsesPropertyMask(t *testing.T) {
	for _, test := range []struct {
		name        string
		requirement privilegeRequirement
		want        bool
	}{
		{name: "graph property read", requirement: privilegeRequirement{Scope: "GRAPH", Action: "READ"}, want: true},
		{name: "other graph action", requirement: privilegeRequirement{Scope: "GRAPH", Action: "TRAVERSE"}},
		{name: "database read", requirement: privilegeRequirement{Scope: "DATABASE", Action: "READ"}},
		{name: "case-insensitive graph read", requirement: privilegeRequirement{Scope: "graph", Action: "read"}, want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := deniedGraphReadIsPropertyMask(test.requirement); got != test.want {
				t.Fatalf("deniedGraphReadIsPropertyMask(%#v) = %v, want %v", test.requirement, got, test.want)
			}
		})
	}
}

func TestGraphPrivilegeElementSelectorsAreCaseSensitive(t *testing.T) {
	tests := []struct {
		name  string
		names []string
		value string
		want  bool
	}{
		{name: "exact label", names: []string{"Person"}, value: "Person", want: true},
		{name: "case-distinct label", names: []string{"Person"}, value: "person"},
		{name: "exact property", names: []string{"email"}, value: "email", want: true},
		{name: "case-distinct property", names: []string{"email"}, value: "Email"},
		{name: "wildcard", names: []string{"*"}, value: "Person", want: true},
		{name: "wildcard does not match wildcard requirement", names: []string{"*"}, value: "*", want: true},
		{name: "narrow selector does not cover wildcard requirement", names: []string{"Person"}, value: "*"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := elementNameListCovers(test.names, test.value); got != test.want {
				t.Fatalf("elementNameListCovers(%v, %q) = %v, want %v", test.names, test.value, got, test.want)
			}
		})
	}
}

func TestSamePrivilegeElementSetUsesScopeSemantics(t *testing.T) {
	tests := []struct {
		name  string
		scope string
		a     []string
		b     []string
		want  bool
	}{
		{name: "graph exact", scope: "GRAPH", a: []string{"Person", "email"}, b: []string{"email", "Person"}, want: true},
		{name: "graph case-distinct", scope: "GRAPH", a: []string{"Person"}, b: []string{"person"}},
		{name: "graph different size", scope: "GRAPH", a: []string{"Person"}, b: []string{"Person", "email"}},
		{name: "graph duplicate is set-equivalent", scope: "GRAPH", a: []string{"Person", "Person"}, b: []string{"Person"}, want: true},
		{name: "graph duplicate cannot mask another selector", scope: "GRAPH", a: []string{"Person", "Person"}, b: []string{"Person", "email"}},
		{name: "database identifiers ignore case", scope: "DATABASE", a: []string{"Sales"}, b: []string{"sales"}, want: true},
		{name: "database duplicate set is case-insensitive", scope: "DATABASE", a: []string{"Sales", "sales"}, b: []string{"SALES"}, want: true},
		{name: "database duplicate cannot mask another identifier", scope: "DATABASE", a: []string{"Sales", "sales"}, b: []string{"Sales", "Support"}},
		{name: "database different identifier", scope: "DATABASE", a: []string{"Sales"}, b: []string{"Support"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := samePrivilegeElementSet(test.scope, test.a, test.b); got != test.want {
				t.Fatalf("samePrivilegeElementSet(%q, %v, %v) = %v, want %v", test.scope, test.a, test.b, got, test.want)
			}
		})
	}
}

func TestSamePrivilegeUserSelectorsUseCaseInsensitiveSets(t *testing.T) {
	base := Privilege{Effect: "GRANT", Scope: "DATABASE", Graph: "gql", Action: "SHOW TRANSACTIONS"}
	duplicateUsers := base
	duplicateUsers.Users = []string{"Alice", "alice"}
	uniqueUser := base
	uniqueUser.Users = []string{"ALICE"}
	if !samePrivilege(duplicateUsers, uniqueUser) {
		t.Fatal("duplicate case-insensitive user selectors should identify the same privilege")
	}
	differentUser := base
	differentUser.Users = []string{"Alice", "Bob"}
	if samePrivilege(duplicateUsers, differentUser) {
		t.Fatal("duplicate user selector masked a different authorized user")
	}
}

func TestPrivilegeEntityCoversSelectorBranches(t *testing.T) {
	tests := []struct {
		name        string
		privilege   Privilege
		requirement privilegeRequirement
		want        bool
	}{
		{name: "secrets management covers named read", privilege: Privilege{Action: "SECRETS MANAGEMENT"}, requirement: privilegeRequirement{Action: "READ SECRETS", Element: "secret"}, want: true},
		{name: "named secret read", privilege: Privilege{Action: "READ SECRETS", Properties: []string{"secret"}}, requirement: privilegeRequirement{Action: "READ SECRETS", Element: "secret"}, want: true},
		{name: "secret selector preserves case", privilege: Privilege{Action: "READ SECRETS", Properties: []string{"Secret"}}, requirement: privilegeRequirement{Action: "READ SECRETS", Element: "secret"}},
		{name: "unfiltered setting", privilege: Privilege{Action: "SHOW SETTING"}, requirement: privilegeRequirement{Action: "SHOW SETTING", Element: "db.checkpoint"}, want: true},
		{name: "empty setting name", privilege: Privilege{Action: "SHOW SETTING", Elements: []string{"db.*"}}, requirement: privilegeRequirement{Action: "SHOW SETTING"}, want: true},
		{name: "setting glob", privilege: Privilege{Action: "SHOW SETTING", Elements: []string{"db.*"}}, requirement: privilegeRequirement{Action: "SHOW SETTING", Element: "db.checkpoint"}, want: true},
		{name: "setting glob miss", privilege: Privilege{Action: "SHOW SETTING", Elements: []string{"db.*"}}, requirement: privilegeRequirement{Action: "SHOW SETTING", Element: "server.bolt"}},
		{name: "label entity kind mismatch", privilege: Privilege{Action: "SET LABEL", EntityKind: "RELATIONSHIP"}, requirement: privilegeRequirement{Action: "SET LABEL", EntityKind: "NODE", Element: "New"}},
		{name: "label token mismatch", privilege: Privilege{Action: "SET LABEL", EntityKind: "NODE", Properties: []string{"New"}}, requirement: privilegeRequirement{Action: "SET LABEL", EntityKind: "NODE", Element: "new"}},
		{name: "label entity selector match", privilege: Privilege{Action: "SET LABEL", EntityKind: "NODE", Elements: []string{"Person"}, Properties: []string{"New"}}, requirement: privilegeRequirement{Action: "SET LABEL", EntityKind: "NODE", Element: "New", TargetElement: "Person"}, want: true},
		{name: "label entity selector mismatch", privilege: Privilege{Action: "SET LABEL", EntityKind: "NODE", Elements: []string{"Person"}, Properties: []string{"New"}}, requirement: privilegeRequirement{Action: "SET LABEL", EntityKind: "NODE", Element: "New", TargetElement: "person"}},
		{name: "label selector without entity scope", privilege: Privilege{Action: "REMOVE LABEL", Properties: []string{"Old"}}, requirement: privilegeRequirement{Action: "REMOVE LABEL", EntityKind: "NODE", Element: "Old"}, want: true},
		{name: "legacy label selector exact", privilege: Privilege{Action: "SET LABEL", EntityKind: "ELEMENT", Elements: []string{"New"}}, requirement: privilegeRequirement{Action: "SET LABEL", EntityKind: "NODE", Element: "New"}, want: true},
		{name: "legacy label selector case miss", privilege: Privilege{Action: "SET LABEL", Elements: []string{"New"}}, requirement: privilegeRequirement{Action: "SET LABEL", EntityKind: "NODE", Element: "new"}},
		{name: "regular entity kind mismatch", privilege: Privilege{Action: "SET PROPERTY", EntityKind: "RELATIONSHIP"}, requirement: privilegeRequirement{Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "email"}},
		{name: "regular element selector mismatch", privilege: Privilege{Action: "SET PROPERTY", EntityKind: "NODE", Elements: []string{"Person"}, Properties: []string{"email"}}, requirement: privilegeRequirement{Action: "SET PROPERTY", EntityKind: "NODE", Element: "person", Property: "email"}},
		{name: "regular property selector mismatch", privilege: Privilege{Action: "SET PROPERTY", EntityKind: "NODE", Elements: []string{"Person"}, Properties: []string{"email"}}, requirement: privilegeRequirement{Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "Email"}},
		{name: "regular exact selectors", privilege: Privilege{Action: "SET PROPERTY", EntityKind: "NODE", Elements: []string{"Person"}, Properties: []string{"email"}}, requirement: privilegeRequirement{Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "email"}, want: true},
		{name: "regular without selectors", privilege: Privilege{Action: "DELETE", EntityKind: "ELEMENT"}, requirement: privilegeRequirement{Action: "DELETE", EntityKind: "NODE", Element: "Person"}, want: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := privilegeEntityCovers(test.privilege, test.requirement); got != test.want {
				t.Fatalf("privilegeEntityCovers(%#v, %#v) = %v, want %v", test.privilege, test.requirement, got, test.want)
			}
		})
	}
}

func TestDeniedReadAllowsOnlySameQueryOwnPropertyWrite(t *testing.T) {
	g := graph.New()
	entityID, err := g.AddNode([]string{"Person"}, graph.Properties{"email": "before@example.test", "name": "Ada"})
	if err != nil {
		t.Fatal(err)
	}
	entity := g.Node(entityID)
	server := &Server{
		users: map[string]User{"alice": {Roles: []string{"deny_reader"}}},
		rolePrivileges: map[string][]Privilege{"deny_reader": {{
			Effect: "DENY", Scope: "GRAPH", Graph: "gql", Action: "READ",
			EntityKind: "NODE", Elements: []string{"Person"}, Properties: []string{"email"},
		}}},
	}
	requester := &connState{principal: "alice", roles: []string{"deny_reader"}}
	tracker := cypher.NewEntityPropertyWriteTracker()
	filter, err := server.entityPropertyAccessFilter(requester, "gql", cypher.Params{cypher.EntityPropertyWriteTrackerParam: tracker})
	if err != nil {
		t.Fatal(err)
	}
	if visible, err := filter("NODE", entity, "email", g); err != nil || visible {
		t.Fatalf("pre-existing denied property visible=%t err=%v, want false", visible, err)
	}
	tracker.Record("NODE", entity, "email")
	if visible, err := filter("NODE", entity, "email", g); err != nil || !visible {
		t.Fatalf("same-query write of denied property visible=%t err=%v, want true", visible, err)
	}
	if visible, err := filter("NODE", entity, "name", g); err != nil || visible {
		t.Fatalf("unwritten property escaped property-scoped read policy: visible=%t err=%v", visible, err)
	}
}

func TestProcedureAuthorizationCoversNestedCalls(t *testing.T) {
	queries := []string{
		"CALL dbms.listConfig()",
		"MATCH (n) CALL dbms.listConfig() YIELD name RETURN name",
		"CALL { CALL dbms.listConfig() YIELD name RETURN name } RETURN name",
		"CALL dbms.components() YIELD name RETURN name UNION CALL dbms.listConfig() YIELD name RETURN name",
		"CYPHER 25 { CALL dbms.listConfig() YIELD name RETURN name UNION ALL CALL dbms.listConfig() YIELD name RETURN name } UNION ALL RETURN 'after' AS name",
		"CYPHER 25 RETURN 1 AS value NEXT CALL dbms.listConfig() YIELD name RETURN name",
		"CYPHER 25 WHEN true THEN { CALL dbms.listConfig() YIELD name RETURN name } ELSE { RETURN 'after' AS name }",
	}
	for _, source := range queries {
		query, err := cypher.Parse(source)
		if err != nil {
			t.Fatalf("parse %q: %v", source, err)
		}
		server := &Server{}
		cs := &connState{principal: "alice", roles: []string{"writer"}}
		if err := server.authorizeProcedureCalls(cs, query); err == nil {
			t.Errorf("unauthorized administrative procedure accepted in %q", source)
		}
		server.rolePrivileges = map[string][]Privilege{"writer": {
			{Effect: "GRANT", Scope: "DBMS", Action: "EXECUTE PROCEDURE dbms.list*"},
			{Effect: "GRANT", Scope: "DBMS", Action: "EXECUTE BOOSTED PROCEDURE dbms.listConfig"},
		}}
		if err := server.authorizeProcedureCalls(cs, query); err != nil {
			t.Errorf("authorized administrative procedure rejected in %q: %v", source, err)
		}
		server.rolePrivileges["writer"] = append(server.rolePrivileges["writer"], Privilege{Effect: "DENY", Scope: "DBMS", Action: "EXECUTE BOOSTED PROCEDURE dbms.listConfig"})
		if err := server.authorizeProcedureCalls(cs, query); err == nil {
			t.Errorf("DENY did not override procedure grants in %q", source)
		}
	}
	nextQuery := &cypher.Query{NextQuery: &cypher.Query{Clauses: []cypher.Clause{cypher.CallClause{Proc: "dbms.listConfig"}}}}
	if err := (&Server{}).authorizeProcedureCalls(&connState{principal: "alice", roles: []string{"writer"}}, nextQuery); err == nil {
		t.Fatal("unauthorized administrative procedure in NextQuery was accepted")
	}
	foreachQuery := &cypher.Query{Clauses: []cypher.Clause{cypher.ForeachClause{Updates: []cypher.Clause{cypher.CallClause{Proc: "dbms.listConfig"}}}}}
	foreachServer := &Server{rolePrivileges: map[string][]Privilege{"writer": {
		{Effect: "GRANT", Scope: "DBMS", Action: "EXECUTE PROCEDURE dbms.list*"},
		{Effect: "GRANT", Scope: "DBMS", Action: "EXECUTE BOOSTED PROCEDURE dbms.listConfig"},
	}}}
	foreachCaller := &connState{principal: "alice", roles: []string{"writer"}}
	if err := foreachServer.authorizeProcedureCalls(foreachCaller, foreachQuery); err != nil {
		t.Fatalf("authorized procedure in FOREACH updates was rejected: %v", err)
	}
	foreachServer.rolePrivileges["writer"] = append(foreachServer.rolePrivileges["writer"], Privilege{
		Effect: "DENY", Scope: "DBMS", Action: "EXECUTE BOOSTED PROCEDURE dbms.listConfig",
	})
	if err := foreachServer.authorizeProcedureCalls(foreachCaller, foreachQuery); err == nil {
		t.Fatal("DENY did not override procedure grants inside FOREACH updates")
	}
}

func TestResolveDynamicPrivilegeTokens(t *testing.T) {
	tests := []struct {
		name   string
		expr   string
		params cypher.Params
		want   []string
		ok     bool
	}{
		{name: "string literal", expr: "'Person'", want: []string{"Person"}, ok: true},
		{name: "list literal", expr: "['Person', 'KNOWS']", want: []string{"Person", "KNOWS"}, ok: true},
		{name: "parameter string list", expr: "$labels", params: cypher.Params{"labels": []string{"Person", "person", "Employee"}}, want: []string{"Person", "Employee"}, ok: true},
		{name: "parameter any list", expr: "$labels", params: cypher.Params{"labels": []any{"Person", "KNOWS"}}, want: []string{"Person", "KNOWS"}, ok: true},
		{name: "parameter non-string list item", expr: "$labels", params: cypher.Params{"labels": []any{"Person", 42}}, ok: false},
		{name: "empty token", expr: "''", ok: false},
		{name: "non-string scalar", expr: "42", ok: false},
		{name: "row-dependent variable", expr: "label", ok: false},
		{name: "empty expression list", ok: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var expressions []cypher.Expr
			if test.expr != "" {
				parsed, err := cypher.Parse("RETURN " + test.expr)
				if err != nil {
					t.Fatalf("parse test expression %q: %v", test.expr, err)
				}
				projection, ok := parsed.Clauses[0].(cypher.ReturnClause)
				if !ok || len(projection.Projection.Items) != 1 {
					t.Fatalf("unexpected parsed expression AST: %#v", parsed.Clauses[0])
				}
				expressions = []cypher.Expr{projection.Projection.Items[0].Expr}
			}
			got, ok := resolveDynamicPrivilegeTokens(expressions, test.params)
			if ok != test.ok || !reflect.DeepEqual(got, test.want) {
				t.Fatalf("resolveDynamicPrivilegeTokens() = %#v, %v; want %#v, %v", got, ok, test.want, test.ok)
			}
		})
	}
}

func TestNextQueryPartAuthorizationTracksReturnedEntityAliases(t *testing.T) {
	queryText := `CYPHER 25 MATCH (p:Person) RETURN p AS author NEXT MATCH (author)-[:WROTE]->(book:Book) RETURN author.name AS name`
	query, err := cypher.Parse(queryText)
	if err != nil {
		t.Fatalf("parse sequential authorization query: %v", err)
	}
	requirements := queryPrivilegeRequirements(query, queryText, nil)
	want := privilegeRequirement{Scope: "GRAPH", Action: "READ", EntityKind: "NODE", Element: "Person", Property: "name"}
	for _, requirement := range requirements {
		if requirement == want {
			return
		}
	}
	t.Fatalf("NEXT authorization requirements omitted property access on returned entity %s: %#v", want.Property, requirements)
}

func TestProcedureYieldEntityOutputsRetainGraphPrivilegeKinds(t *testing.T) {
	tests := []struct {
		query string
		want  privilegeRequirement
	}{
		{
			query: `CALL db.index.fulltext.queryNodes('docs', 'Ada') YIELD node AS hit SET hit.reviewed = true`,
			want:  privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "*", Property: "reviewed"},
		},
		{
			query: `CALL db.index.fulltext.queryRelationships('docs', 'Ada') YIELD relationship AS edge SET edge.reviewed = true`,
			want:  privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "RELATIONSHIP", Element: "*", Property: "reviewed"},
		},
	}
	for _, test := range tests {
		query, err := cypher.Parse(test.query)
		if err != nil {
			t.Fatalf("parse %q: %v", test.query, err)
		}
		if got := queryPrivilegeRequirements(query, test.query, nil); !slices.Contains(got, test.want) {
			t.Errorf("procedure entity output lost its kind in %q: missing %#v in %#v", test.query, test.want, got)
		}
	}
	database, err := db.OpenSingleFile(t.TempDir() + "/procedure-yield-authorization.gqlite")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.Query(`CREATE (:Doc {reviewed: false})`); err != nil {
		t.Fatal(err)
	}
	server := NewServerWithUsers(database, "gql", map[string]User{"alice": {Password: "secret", Roles: []string{"procedure_writer"}}})
	server.rolePrivileges["procedure_writer"] = []Privilege{
		{Effect: "GRANT", Scope: "DATABASE", Action: "ACCESS", Graph: "gql"},
		{Effect: "GRANT", Scope: "DBMS", Action: "EXECUTE PROCEDURE db.index.fulltext.queryNodes"},
		{Effect: "GRANT", Scope: "DBMS", Action: "EXECUTE PROCEDURE db.index.fulltext.queryRelationships"},
		{Effect: "GRANT", Scope: "GRAPH", Action: "SET PROPERTY", Graph: "gql", EntityKind: "NODE", Elements: []string{"*"}, Properties: []string{"reviewed"}},
		{Effect: "GRANT", Scope: "GRAPH", Action: "SET PROPERTY", Graph: "gql", EntityKind: "RELATIONSHIP", Elements: []string{"*"}, Properties: []string{"reviewed"}},
	}
	requester := &connState{principal: "alice", roles: []string{"procedure_writer"}, database: "gql"}
	for _, test := range tests {
		parsed, _ := cypher.Parse(test.query)
		requirements := queryPrivilegeRequirements(parsed, test.query, nil)
		_, explicit := server.privilegeDecision(requester, parsed, test.query, nil)
		if !explicit {
			t.Errorf("procedure output privileges are not all explicit for %q: %#v", test.query, requirements)
		}
		if err := server.authorizeQuery(requester, test.query); err != nil {
			t.Errorf("procedure NODE/RELATIONSHIP output rejected with matching typed graph grant for %q: %v", test.query, err)
		}
	}

	query, err := cypher.Parse(`CALL db.index.fulltext.queryNodes('docs', 'Ada') YIELD score AS metric RETURN metric`)
	if err != nil {
		t.Fatalf("parse scalar procedure output: %v", err)
	}
	call, ok := query.Clauses[0].(cypher.CallClause)
	if !ok {
		t.Fatalf("expected CALL clause, got %T", query.Clauses[0])
	}
	if got := procedureEntityYieldBindings(call); len(got) != 0 {
		t.Errorf("scalar output unexpectedly acquired entity provenance: %#v", got)
	}
	if got := procedureEntityYieldBindings(cypher.CallClause{Proc: "missing.procedure", InQuery: true, Yields: []cypher.YieldItem{{Col: "node"}}}); len(got) != 0 {
		t.Errorf("unknown procedure unexpectedly acquired entity provenance: %#v", got)
	}
}

func TestEntityProvenanceSurvivesValuePreservingAliases(t *testing.T) {
	tests := []struct {
		query string
		want  privilegeRequirement
	}{
		{`CYPHER 25 MATCH (n:Person), (m:Person) LET selected = coalesce(n, m) SET selected.name = 'Ada'`, privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "name"}},
		{`CYPHER 25 MATCH (n:Person), (m:Robot) LET selected = coalesce(n, m) SET selected.name = 'Ada'`, privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "*", Property: "name"}},
		{`CYPHER 25 MATCH (n:Person), ()-[r:KNOWS]->() LET selected = coalesce(n, r) SET selected.name = 'Ada'`, privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "ELEMENT", Element: "*", Property: "name"}},
		{`CYPHER 25 MATCH (n:Person), (m:Person) LET selected = CASE WHEN true THEN n ELSE m END SET selected.name = 'Ada'`, privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "name"}},
		{`CYPHER 25 MATCH (n:Person) LET people = [n] LET selected = head(people) SET selected.name = 'Ada'`, privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "name"}},
		{`CYPHER 25 MATCH (n:Person) LET selected = head([(m:Person) | m]) SET selected.name = 'Ada'`, privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "name"}},
		{`CYPHER 25 MATCH (n:Person) LET selected = CASE WHEN true THEN n ELSE 'scalar' END SET selected.name = 'Ada'`, privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "ELEMENT", Element: "*", Property: "name"}},
	}
	for _, test := range tests {
		query, err := cypher.Parse(test.query)
		if err != nil {
			t.Fatalf("parse %q: %v", test.query, err)
		}
		if got := queryPrivilegeRequirements(query, test.query, nil); !slices.Contains(got, test.want) {
			t.Errorf("value-preserving alias has wrong provenance for %q: missing %#v from %#v", test.query, test.want, got)
		}
	}

	const singleKind = `CYPHER 25 MATCH (n:Person), (m:Person) LET selected = coalesce(n, m) SET selected.name = 'Ada'`
	database, err := db.OpenSingleFile(t.TempDir() + "/coalesce-authorization.gqlite")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.Query(`CREATE (:Person {name: 'seed'}), (:Person {name: 'other'})`); err != nil {
		t.Fatal(err)
	}
	server := NewServerWithUsers(database, "gql", map[string]User{"alice": {Password: "secret", Roles: []string{"writer", "person_writer"}}})
	server.rolePrivileges["person_writer"] = []Privilege{
		{Effect: "GRANT", Scope: "DATABASE", Action: "ACCESS", Graph: "gql"},
		{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "gql", EntityKind: "NODE", Elements: []string{"Person"}},
		{Effect: "GRANT", Scope: "GRAPH", Action: "SET PROPERTY", Graph: "gql", EntityKind: "NODE", Elements: []string{"Person"}, Properties: []string{"name"}},
	}
	requester := &connState{principal: "alice", roles: []string{"writer", "person_writer"}, database: "gql"}
	if err := server.authorizeQuery(requester, singleKind); err != nil {
		t.Fatalf("scoped Person grant rejected coalesce alias: %v", err)
	}
	if _, err := database.Query(singleKind); err != nil {
		t.Fatalf("execute coalesce alias mutation on single-file DB: %v", err)
	}
	const patternComp = `CYPHER 25 MATCH (n:Person) LET selected = head([(m:Person) | m]) SET selected.name = 'Ada'`
	if err := server.authorizeQuery(requester, patternComp); err != nil {
		t.Fatalf("scoped Person grant rejected pattern-comprehension entity: %v", err)
	}
	if _, err := database.Query(patternComp); err != nil {
		t.Fatalf("execute pattern-comprehension entity mutation on single-file DB: %v", err)
	}

	vars := map[string]privilegeRequirement{
		"person": {EntityKind: "NODE", Element: "Person"},
		"robot":  {EntityKind: "NODE", Element: "Robot"},
		"edge":   {EntityKind: "RELATIONSHIP", Element: "KNOWS"},
	}
	lists := map[string]privilegeRequirement{"people": vars["person"]}
	for _, test := range []struct {
		name       string
		expression cypher.Expr
		want       privilegeRequirement
		ok         bool
	}{
		{"direct entity", cypher.VarExpr{Name: "person"}, vars["person"], true},
		{"scalar", cypher.LitExpr{Val: 1}, privilegeRequirement{}, false},
		{"coalesce entity and null", cypher.CallExpr{Name: "coalesce", Args: []cypher.Expr{cypher.VarExpr{Name: "person"}, cypher.LitExpr{Val: nil}}}, vars["person"], true},
		{"coalesce different labels", cypher.CallExpr{Name: "coalesce", Args: []cypher.Expr{cypher.VarExpr{Name: "person"}, cypher.VarExpr{Name: "robot"}}}, privilegeRequirement{EntityKind: "NODE", Element: "*"}, true},
		{"coalesce different kinds", cypher.CallExpr{Name: "coalesce", Args: []cypher.Expr{cypher.VarExpr{Name: "person"}, cypher.VarExpr{Name: "edge"}}}, privilegeRequirement{EntityKind: "ELEMENT", Element: "*"}, true},
		{"coalesce unknown branch", cypher.CallExpr{Name: "coalesce", Args: []cypher.Expr{cypher.VarExpr{Name: "person"}, cypher.VarExpr{Name: "unknown"}}}, privilegeRequirement{}, false},
		{"coalesce nested entity expression", cypher.CallExpr{Name: "coalesce", Args: []cypher.Expr{cypher.CallExpr{Name: "head", Args: []cypher.Expr{cypher.VarExpr{Name: "people"}}}, cypher.VarExpr{Name: "person"}}}, vars["person"], true},
		{"coalesce nested unknown expression", cypher.CallExpr{Name: "coalesce", Args: []cypher.Expr{cypher.CallExpr{Name: "head", Args: []cypher.Expr{cypher.VarExpr{Name: "missing"}}}, cypher.VarExpr{Name: "person"}}}, privilegeRequirement{}, false},
		{"empty coalesce", cypher.CallExpr{Name: "coalesce"}, privilegeRequirement{}, false},
		{"head of entity list", cypher.CallExpr{Name: "head", Args: []cypher.Expr{cypher.VarExpr{Name: "people"}}}, vars["person"], true},
		{"indexed entity list", cypher.IndexExpr{Target: cypher.VarExpr{Name: "people"}, Index: cypher.LitExpr{Val: int64(0)}}, vars["person"], true},
		{"indexed unknown list", cypher.IndexExpr{Target: cypher.VarExpr{Name: "missing"}, Index: cypher.LitExpr{Val: int64(0)}}, privilegeRequirement{}, false},
		{"head of tailed entity list", cypher.CallExpr{Name: "head", Args: []cypher.Expr{cypher.CallExpr{Name: "tail", Args: []cypher.Expr{cypher.VarExpr{Name: "people"}}}}}, vars["person"], true},
		{"head of reversed entity list", cypher.CallExpr{Name: "head", Args: []cypher.Expr{cypher.CallExpr{Name: "reverse", Args: []cypher.Expr{cypher.VarExpr{Name: "people"}}}}}, vars["person"], true},
		{"head of expression list with null", cypher.CallExpr{Name: "head", Args: []cypher.Expr{cypher.ListExpr{Elems: []cypher.Expr{cypher.CallExpr{Name: "coalesce", Args: []cypher.Expr{cypher.VarExpr{Name: "person"}, cypher.LitExpr{Val: nil}}}, cypher.LitExpr{Val: nil}}}}}, vars["person"], true},
		{"last of collected entity", cypher.CallExpr{Name: "last", Args: []cypher.Expr{cypher.CallExpr{Name: "collect", Args: []cypher.Expr{cypher.VarExpr{Name: "person"}}}}}, vars["person"], true},
		{"head of scalar", cypher.CallExpr{Name: "head", Args: []cypher.Expr{cypher.ListExpr{Elems: []cypher.Expr{cypher.LitExpr{Val: 1}}}}}, privilegeRequirement{}, false},
		{"head wrong arity", cypher.CallExpr{Name: "head"}, privilegeRequirement{}, false},
		{"unrelated function", cypher.CallExpr{Name: "size", Args: []cypher.Expr{cypher.ListExpr{}}}, privilegeRequirement{}, false},
		{"case same entity", cypher.CaseExpr{Whens: []cypher.CaseWhen{{Then: cypher.VarExpr{Name: "person"}}}, Else: cypher.VarExpr{Name: "person"}}, vars["person"], true},
		{"case different labels", cypher.CaseExpr{Whens: []cypher.CaseWhen{{Then: cypher.VarExpr{Name: "person"}}}, Else: cypher.VarExpr{Name: "robot"}}, privilegeRequirement{EntityKind: "NODE", Element: "*"}, true},
		{"case mixed kinds", cypher.CaseExpr{Whens: []cypher.CaseWhen{{Then: cypher.VarExpr{Name: "person"}}}, Else: cypher.VarExpr{Name: "edge"}}, privilegeRequirement{EntityKind: "ELEMENT", Element: "*"}, true},
		{"case scalar branch", cypher.CaseExpr{Whens: []cypher.CaseWhen{{Then: cypher.VarExpr{Name: "person"}}}, Else: cypher.LitExpr{Val: "scalar"}}, privilegeRequirement{}, false},
		{"empty case", cypher.CaseExpr{}, privilegeRequirement{}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, ok := cypher25EntityExpressionSelector(test.expression, vars, lists)
			if got != test.want || ok != test.ok {
				t.Fatalf("entity expression selector = (%#v, %v), want (%#v, %v)", got, ok, test.want, test.ok)
			}
		})
	}
	if got, ok := cypher25MergeEntitySelectors(nil); ok || got != (privilegeRequirement{}) {
		t.Fatalf("empty selector merge = (%#v, %v), want no selector", got, ok)
	}
}

func TestTransactionalMergeAuthorizationIncludesOnCreateAssignments(t *testing.T) {
	queryText := `CYPHER 25 UNWIND [1,2] AS item CALL (item) { MERGE (n:TxMerge {batchKey: item}) ON CREATE SET n.txValue = item RETURN n.batchKey AS batchKey, n.txValue AS txValue } IN TRANSACTIONS OF 1 ROW RETURN batchKey, txValue ORDER BY batchKey`
	query, err := cypher.Parse(queryText)
	if err != nil {
		t.Fatal(err)
	}
	requirements := queryPrivilegeRequirements(query, queryText, nil)
	want := privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "TxMerge", Property: "txValue"}
	if !slices.Contains(requirements, want) {
		t.Fatalf("transactional MERGE omitted ON CREATE assignment privilege %#v: %#v", want, requirements)
	}
}

func TestMergeSetItemsProduceScopedWriteRequirements(t *testing.T) {
	selector := privilegeRequirement{EntityKind: "NODE", Element: "Person"}
	targetSelectors := func(target cypher.Expr) []privilegeRequirement {
		if variable, ok := target.(cypher.VarExpr); ok {
			switch variable.Name {
			case "unbound":
				return nil
			case "untyped":
				return []privilegeRequirement{{EntityKind: "NODE"}}
			}
		}
		return []privilegeRequirement{selector}
	}
	target := cypher.VarExpr{Name: "n"}
	items := []cypher.SetItem{
		{Kind: cypher.SetAddLabels, Target: target, Labels: []string{"Ready"}},
		{Kind: cypher.SetAddLabels, Target: target, DynamicLabels: []cypher.Expr{cypher.LitExpr{Val: "Dynamic"}}},
		{Kind: cypher.SetAddLabels, Target: target, DynamicLabels: []cypher.Expr{cypher.VarExpr{Name: "labelName"}}},
		{Kind: cypher.SetAddLabels, Target: target, DynamicLabels: []cypher.Expr{cypher.ListExpr{}}},
		{Kind: cypher.SetAddLabels, Target: cypher.VarExpr{Name: "untyped"}, Labels: []string{"FallbackTarget"}},
		{Kind: cypher.SetProp, Target: target, Key: "static"},
		{Kind: cypher.SetProp, Target: target, DynamicKey: cypher.LitExpr{Val: "resolved"}},
		{Kind: cypher.SetProp, Target: target, DynamicKey: cypher.VarExpr{Name: "propertyName"}},
		{Kind: cypher.SetProp, Target: cypher.VarExpr{Name: "unbound"}, Key: "ignored"},
		{Kind: cypher.SetProp, Target: cypher.VarExpr{Name: "untyped"}, Key: "fallback"},
		{Kind: cypher.SetAllProps, Target: target, Value: cypher.MapExpr{Keys: []string{"alpha", "beta"}}},
		{Kind: cypher.SetAllProps, Target: target, Value: cypher.MapExpr{}},
		{Kind: cypher.SetMergeProps, Target: target, Value: cypher.MapExpr{Keys: []string{"gamma"}}},
		{Kind: cypher.SetMergeProps, Target: target, Value: cypher.LitExpr{Val: nil}},
	}
	got := mergeSetPrivilegeRequirements(items, nil, targetSelectors)
	wants := []privilegeRequirement{
		{Scope: "GRAPH", Action: "SET LABEL", EntityKind: "NODE", Element: "Ready", TargetElement: "Person"},
		{Scope: "GRAPH", Action: "SET LABEL", EntityKind: "NODE", Element: "Dynamic", TargetElement: "Person"},
		{Scope: "GRAPH", Action: "SET LABEL", EntityKind: "NODE", Element: "*", TargetElement: "Person"},
		{Scope: "GRAPH", Action: "SET LABEL", EntityKind: "NODE", Element: "*", TargetElement: "Person"},
		{Scope: "GRAPH", Action: "SET LABEL", EntityKind: "NODE", Element: "FallbackTarget", TargetElement: "*"},
		{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "static"},
		{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "*", Property: "fallback"},
		{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "resolved"},
		{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "*"},
		{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "alpha"},
		{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "beta"},
		{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "*"},
		{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "gamma"},
		{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "*"},
	}
	for _, want := range wants {
		if !slices.Contains(got, want) {
			t.Errorf("MERGE SET authorization omitted %#v from %#v", want, got)
		}
	}
	if len(got) != len(wants) {
		t.Fatalf("MERGE SET requirements = %#v, want exactly %#v", got, wants)
	}
}

func TestConditionalPrivilegeRequirementsFollowConstantBranch(t *testing.T) {
	queries := []struct {
		name       string
		condition  string
		source     string
		wantLabels []string
	}{
		{name: "true selects then", condition: "true", wantLabels: []string{"Then"}},
		{name: "false selects else", condition: "false", wantLabels: []string{"Else"}},
		{name: "row-dependent condition remains conservative", condition: "chooseThen", wantLabels: []string{"Then", "Else"}},
		{name: "non-boolean condition remains conservative", condition: "1", wantLabels: []string{"Then", "Else"}},
		{name: "condition evaluation error remains conservative", condition: "1 / 0 > 0", wantLabels: []string{"Then", "Else"}},
		{name: "false without else selects no write branch", source: `CYPHER 25 WHEN false THEN { CREATE (:Then) RETURN 'then' AS branch }`},
		{name: "first matching branch wins", source: `CYPHER 25 WHEN false THEN { CREATE (:Else) RETURN 'else' AS branch } WHEN true THEN { CREATE (:Then) RETURN 'then' AS branch } ELSE { CREATE (:Else) RETURN 'else' AS branch }`, wantLabels: []string{"Then"}},
	}
	for _, test := range queries {
		t.Run(test.name, func(t *testing.T) {
			queryText := test.source
			if queryText == "" {
				queryText = `CYPHER 25 WHEN ` + test.condition + ` THEN { CREATE (:Then) RETURN 'then' AS branch } ELSE { CREATE (:Else) RETURN 'else' AS branch }`
			}
			query, err := cypher.Parse(queryText)
			if err != nil {
				t.Fatal(err)
			}
			got := queryPrivilegeRequirements(query, queryText, nil)
			var labels []string
			for _, requirement := range got {
				if requirement.Action == "CREATE" {
					labels = append(labels, requirement.Element)
				}
			}
			if !slices.Equal(labels, test.wantLabels) {
				t.Fatalf("conditional CREATE selectors = %#v, want %#v; all requirements: %#v", labels, test.wantLabels, got)
			}
		})
	}
}

func TestCypher25PathEntityListSelectors(t *testing.T) {
	tests := []struct {
		name          string
		pattern       cypher.Pattern
		params        cypher.Params
		wantNodes     privilegeRequirement
		wantRelations privilegeRequirement
	}{
		{
			name: "fixed path",
			pattern: cypher.Pattern{Elements: []cypher.PatternElem{
				cypher.NodeElem{Labels: []string{"Person"}}, cypher.RelElem{Types: []string{"KNOWS"}}, cypher.NodeElem{Labels: []string{"Person"}},
			}},
			wantNodes:     privilegeRequirement{EntityKind: "NODE", Element: "Person"},
			wantRelations: privilegeRequirement{EntityKind: "RELATIONSHIP", Element: "KNOWS"},
		},
		{
			name: "different node and relationship tokens widen",
			pattern: cypher.Pattern{Elements: []cypher.PatternElem{
				cypher.NodeElem{Labels: []string{"Person"}}, cypher.RelElem{Types: []string{"KNOWS", "WORKS_WITH"}}, cypher.NodeElem{Labels: []string{"Robot"}},
			}},
			wantNodes:     privilegeRequirement{EntityKind: "NODE", Element: "*"},
			wantRelations: privilegeRequirement{EntityKind: "RELATIONSHIP", Element: "*"},
		},
		{
			name: "label expression",
			pattern: cypher.Pattern{Elements: []cypher.PatternElem{cypher.NodeElem{LabelExpr: &cypher.LabelExpr{
				Op: "and", Left: &cypher.LabelExpr{Op: "name", Name: "Person"}, Right: &cypher.LabelExpr{Op: "name", Name: "Employee"},
			}}}},
			wantNodes: privilegeRequirement{EntityKind: "NODE", Element: "*"},
		},
		{
			name: "known dynamic tokens",
			pattern: cypher.Pattern{Elements: []cypher.PatternElem{
				cypher.NodeElem{DynamicLabels: []cypher.Expr{cypher.LitExpr{Val: "Person"}}}, cypher.RelElem{DynamicTypes: []cypher.Expr{cypher.LitExpr{Val: "KNOWS"}}},
			}},
			wantNodes:     privilegeRequirement{EntityKind: "NODE", Element: "Person"},
			wantRelations: privilegeRequirement{EntityKind: "RELATIONSHIP", Element: "KNOWS"},
		},
		{
			name: "unresolved dynamic tokens widen",
			pattern: cypher.Pattern{Elements: []cypher.PatternElem{
				cypher.NodeElem{DynamicLabels: []cypher.Expr{cypher.ParamExpr{Name: "label"}}}, cypher.RelElem{DynamicTypes: []cypher.Expr{cypher.ParamExpr{Name: "type"}}},
			}},
			wantNodes:     privilegeRequirement{EntityKind: "NODE", Element: "*"},
			wantRelations: privilegeRequirement{EntityKind: "RELATIONSHIP", Element: "*"},
		},
		{
			name: "complex dynamic label expression widens",
			pattern: cypher.Pattern{Elements: []cypher.PatternElem{cypher.NodeElem{LabelExpr: &cypher.LabelExpr{
				Op: "or", Left: &cypher.LabelExpr{Op: "name", Name: "Person"}, Right: &cypher.LabelExpr{Op: "dynamic", Dynamic: cypher.LitExpr{Val: "Robot"}},
			}}}},
			wantNodes: privilegeRequirement{EntityKind: "NODE", Element: "*"},
		},
		{
			name:          "unlabeled path and untyped relationship widen",
			pattern:       cypher.Pattern{Elements: []cypher.PatternElem{cypher.NodeElem{}, cypher.RelElem{}, cypher.NodeElem{}}},
			wantNodes:     privilegeRequirement{EntityKind: "NODE", Element: "*"},
			wantRelations: privilegeRequirement{EntityKind: "RELATIONSHIP", Element: "*"},
		},
		{
			name: "prefix and quantified body",
			pattern: cypher.Pattern{
				Prefix:     &cypher.Pattern{Elements: []cypher.PatternElem{cypher.NodeElem{Labels: []string{"Person"}}}},
				Quantified: &cypher.QuantifiedPattern{Pattern: cypher.Pattern{Elements: []cypher.PatternElem{cypher.RelElem{Types: []string{"KNOWS"}}, cypher.NodeElem{Labels: []string{"Person"}}}}},
			},
			wantNodes:     privilegeRequirement{EntityKind: "NODE", Element: "Person"},
			wantRelations: privilegeRequirement{EntityKind: "RELATIONSHIP", Element: "KNOWS"},
		},
		{name: "empty pattern"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			gotNodes, gotRelationships := cypher25PathEntityListSelectors(test.pattern, test.params)
			if gotNodes != test.wantNodes || gotRelationships != test.wantRelations {
				t.Fatalf("path entity selectors = (%#v, %#v), want (%#v, %#v)", gotNodes, gotRelationships, test.wantNodes, test.wantRelations)
			}
		})
	}
	pathLists := map[string]privilegeRequirement{
		cypher25PathEntityListKey("p", "nodes"):         {EntityKind: "NODE", Element: "Person"},
		cypher25PathEntityListKey("p", "relationships"): {EntityKind: "RELATIONSHIP", Element: "KNOWS"},
	}
	clearCypher25PathEntityListBindings(pathLists, "")
	if len(pathLists) != 2 {
		t.Fatalf("empty path alias unexpectedly cleared bindings: %#v", pathLists)
	}
	clearCypher25PathEntityListBindings(pathLists, "p")
	if len(pathLists) != 0 {
		t.Fatalf("path alias clearing left stale bindings: %#v", pathLists)
	}
}

func TestCypher25EntityAliasesRetainGraphPrivilegeSelectors(t *testing.T) {
	queries := []struct {
		text string
		want privilegeRequirement
	}{
		{text: `CYPHER 25 MATCH (n:Person) LET alias = n SET alias.name = 'Ada'`, want: privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "name"}},
		{text: `CYPHER 25 MATCH (n:Person) FOR alias IN [n] SET alias.name = 'Ada'`, want: privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "name"}},
		{text: `CYPHER 25 MATCH (n:Person) LET people = [n] FOR alias IN people SET alias.name = 'Ada'`, want: privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "name"}},
		{text: `CYPHER 25 MATCH (n:Person) LET people = [n] LET morePeople = people FOR alias IN morePeople SET alias.name = 'Ada'`, want: privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "name"}},
		{text: `CYPHER 25 MATCH (n:Person) WITH n AS alias SET alias.name = 'Ada'`, want: privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "name"}},
		{text: `CYPHER 25 MATCH (n:Person) WITH collect(n) AS people FOR alias IN people SET alias.name = 'Ada'`, want: privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "name"}},
		{text: `CYPHER 25 MATCH (n:Person) LET people = [item IN [n] | item] FOR alias IN people SET alias.name = 'Ada'`, want: privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "name"}},
		{text: `CYPHER 25 MATCH (n:Person) WITH collect(n) AS people LET selected = people[0] SET selected.name = 'Ada'`, want: privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "name"}},
		{text: `CYPHER 25 MATCH (n:Person) WITH collect(n) AS people LET reversed = reverse(tail(people)) FOR alias IN reversed SET alias.name = 'Ada'`, want: privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "name"}},
		{text: `CYPHER 25 MATCH (n:Person), (m:Person) LET people = [coalesce(n, m), null] LET selected = people[1..][0] SET selected.name = 'Ada'`, want: privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "name"}},
		{text: `CYPHER 25 MATCH p = (a:Person)-[:KNOWS]->(b:Person) LET selected = head(nodes(p)) SET selected.name = 'Ada'`, want: privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "name"}},
		{text: `CYPHER 25 MATCH p = (a:Person)-[r:KNOWS]->(b:Person) LET selected = head(relationships(p)) SET selected.since = 2021`, want: privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "RELATIONSHIP", Element: "KNOWS", Property: "since"}},
		{text: `CYPHER 25 MATCH p = (a:Person)-[:KNOWS]->(b:Person) LET q = p LET selected = head(nodes(q)) SET selected.name = 'Ada'`, want: privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "name"}},
		{text: `CYPHER 25 MATCH p = (a:Person)-[:KNOWS]->(b:Person) WITH p LET selected = head(nodes(p)) SET selected.name = 'Ada'`, want: privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "name"}},
		{text: `CYPHER 25 MATCH p = (a:Person)-[:KNOWS]->(b:Person) WITH p AS q LET selected = head(nodes(q)) SET selected.name = 'Ada'`, want: privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "name"}},
		{text: `CYPHER 25 MATCH p = (a:Person)-[:KNOWS]->(b:Person) RETURN p AS q NEXT LET selected = head(nodes(q)) SET selected.name = 'Ada'`, want: privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "name"}},
		{text: `CYPHER 25 MATCH (n:Person) LET selected = head([(root:Person) ((a:Person)-[:KNOWS]->(b:Person)){1,2} (tail:Person) | head(b)]) SET selected.name = 'Ada'`, want: privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "name"}},
		{text: `CYPHER 25 MATCH (n:Person) LET selected = head([p = (a:Person)-[:KNOWS]->(b:Person) | head(nodes(p))]) SET selected.name = 'Ada'`, want: privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "name"}},
		{text: `CYPHER 25 MATCH (n:Person) WITH collect(coalesce(head([(root:Person) ((a:Person)-[:KNOWS]->(b:Person)){1,2} (tail:Person) | head(b)]), n)) AS selected FOR alias IN selected SET alias.name = 'Ada'`, want: privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "name"}},
		{text: `CYPHER 25 MATCH ()-[r:KNOWS]->() LET alias = r SET alias.since = 2021`, want: privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "RELATIONSHIP", Element: "KNOWS", Property: "since"}},
		{text: `CYPHER 25 MATCH ()-[r:KNOWS]->() FOR alias IN [r] SET alias.since = 2021`, want: privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "RELATIONSHIP", Element: "KNOWS", Property: "since"}},
	}
	for _, test := range queries {
		query, err := cypher.Parse(test.text)
		if err != nil {
			t.Fatalf("parse %q: %v", test.text, err)
		}
		if got := queryPrivilegeRequirements(query, test.text, nil); !slices.Contains(got, test.want) {
			t.Errorf("entity alias lost its graph selector for %q: missing %#v in %#v", test.text, test.want, got)
		}
	}

	database, err := db.OpenSingleFile(t.TempDir() + "/alias-authorization.gqlite")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.Query(`CREATE (:Person {name: 'seed'})`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:Person)-[:KNOWS {since: 2020}]->(:Person)`); err != nil {
		t.Fatal(err)
	}
	server := NewServerWithUsers(database, "gql", map[string]User{"alice": {Password: "secret", Roles: []string{"person_writer"}}})
	server.rolePrivileges["person_writer"] = []Privilege{
		{Effect: "GRANT", Scope: "DATABASE", Action: "ACCESS", Graph: "gql"},
		{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "gql", EntityKind: "NODE", Elements: []string{"Person"}},
		{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "gql", EntityKind: "NODE", Elements: []string{"*"}},
		{Effect: "GRANT", Scope: "GRAPH", Action: "SET PROPERTY", Graph: "gql", EntityKind: "NODE", Elements: []string{"Person"}, Properties: []string{"name"}},
		{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "gql", EntityKind: "RELATIONSHIP", Elements: []string{"KNOWS"}},
		{Effect: "GRANT", Scope: "GRAPH", Action: "SET PROPERTY", Graph: "gql", EntityKind: "RELATIONSHIP", Elements: []string{"KNOWS"}, Properties: []string{"since"}},
	}
	requester := &connState{principal: "alice", roles: []string{"person_writer"}, database: "gql"}
	for _, test := range queries {
		if err := server.authorizeQuery(requester, test.text); err != nil {
			t.Errorf("specific graph property grant rejected entity alias query %q: %v", test.text, err)
			continue
		}
		if _, err := database.Query(test.text); err != nil {
			t.Errorf("execute authorized entity alias query %q: %v", test.text, err)
		}
	}

	query, err := cypher.Parse(`CYPHER 25 MATCH (n:Person), (r:Robot) FOR alias IN [n, r] SET alias.name = 'Ada'`)
	if err != nil {
		t.Fatalf("parse heterogeneous FOR query: %v", err)
	}
	wantFailClosed := privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "*", Property: "name"}
	if got := queryPrivilegeRequirements(query, `CYPHER 25 MATCH (n:Person), (r:Robot) FOR alias IN [n, r] SET alias.name = 'Ada'`, nil); !slices.Contains(got, wantFailClosed) {
		t.Errorf("mixed-label FOR input did not broaden to the node wildcard: missing %#v in %#v", wantFailClosed, got)
	}
	stalePath := `CYPHER 25 MATCH p = (a:Person)-[:KNOWS]->(b:Person) WITH 1 AS p LET selected = head(nodes(p)) SET selected.name = 'Ada'`
	stalePathQuery, err := cypher.Parse(stalePath)
	if err != nil {
		t.Fatalf("parse stale path-shadowing query: %v", err)
	}
	wantStalePathFailClosed := privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "ELEMENT", Element: "*", Property: "name"}
	if got := queryPrivilegeRequirements(stalePathQuery, stalePath, nil); !slices.Contains(got, wantStalePathFailClosed) {
		t.Errorf("path selector survived scalar shadowing: missing fail-closed requirement %#v in %#v", wantStalePathFailClosed, got)
	}
	unexportedPath := `CYPHER 25 MATCH p = (a:Person)-[:KNOWS]->(b:Person) RETURN 1 AS value NEXT LET selected = head(nodes(p)) SET selected.name = 'Ada'`
	unexportedPathQuery, err := cypher.Parse(unexportedPath)
	if err != nil {
		t.Fatalf("parse unexported path query: %v", err)
	}
	gotUnexportedPath := queryPrivilegeRequirements(unexportedPathQuery, unexportedPath, nil)
	if slices.Contains(gotUnexportedPath, privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "name"}) {
		t.Errorf("unprojected path selector crossed NEXT boundary: %#v", gotUnexportedPath)
	}

	known := map[string]privilegeRequirement{"n": {EntityKind: "NODE", Element: "Person"}}
	for _, clause := range []cypher.Clause{
		cypher.LetClause{Items: []cypher.ReturnItem{
			{Expr: cypher.LitExpr{Val: 1}, Alias: "notEntity"},
			{Expr: cypher.VarExpr{Name: "n"}},
			{Expr: cypher.VarExpr{Name: "unknown"}, Alias: "unknown"},
		}},
		cypher.ForClause{List: cypher.LitExpr{Val: 1}, Var: "item"},
		cypher.ForClause{List: cypher.ListExpr{}, Var: "item"},
		cypher.ForClause{List: cypher.ListExpr{Elems: []cypher.Expr{cypher.LitExpr{Val: 1}}}, Var: "item"},
		cypher.ForClause{List: cypher.ListExpr{Elems: []cypher.Expr{cypher.VarExpr{Name: "unknown"}}}, Var: "item"},
		cypher.ForClause{List: cypher.ListExpr{Elems: []cypher.Expr{cypher.VarExpr{Name: "n"}}}},
	} {
		if bindings := cypher25EntityAliasBindings(clause, known, nil); len(bindings) != 0 {
			t.Errorf("invalid or scalar entity alias clause %#v produced selectors %#v", clause, bindings)
		}
	}
	for _, selector := range []privilegeRequirement{{EntityKind: "NODE"}, {Element: "Person"}} {
		bindings := cypher25EntityAliasBindings(cypher.ForClause{
			Var: "item", List: cypher.ListExpr{Elems: []cypher.Expr{cypher.VarExpr{Name: "n"}}},
		}, map[string]privilegeRequirement{"n": selector}, nil)
		if len(bindings) != 0 {
			t.Errorf("incomplete selector %#v escaped FOR fail-closed handling: %#v", selector, bindings)
		}
	}
	for _, test := range []struct {
		expression cypher.Expr
		vars       map[string]privilegeRequirement
		lists      map[string]privilegeRequirement
		want       privilegeRequirement
		ok         bool
	}{
		{expression: cypher.ListExpr{Elems: []cypher.Expr{cypher.VarExpr{Name: "n"}}}, vars: known, want: known["n"], ok: true},
		{expression: cypher.VarExpr{Name: "nodes"}, lists: map[string]privilegeRequirement{"nodes": known["n"]}, want: known["n"], ok: true},
		{expression: cypher.CallExpr{Name: "collect", Args: []cypher.Expr{cypher.VarExpr{Name: "n"}}}, vars: known, want: known["n"], ok: true},
		{expression: cypher.CallExpr{Name: "collect", Args: []cypher.Expr{cypher.CallExpr{Name: "head", Args: []cypher.Expr{cypher.VarExpr{Name: "people"}}}}}, vars: known, lists: map[string]privilegeRequirement{"people": known["n"]}, want: known["n"], ok: true},
		{expression: cypher.CallExpr{Name: "collect", Args: []cypher.Expr{cypher.CallExpr{Name: "coalesce", Args: []cypher.Expr{cypher.VarExpr{Name: "person"}, cypher.LitExpr{Val: nil}}}}}, vars: map[string]privilegeRequirement{"person": {EntityKind: "NODE", Element: "Person"}}, want: privilegeRequirement{EntityKind: "NODE", Element: "Person"}, ok: true},
		{expression: cypher.CallExpr{Name: "collect", Args: []cypher.Expr{cypher.CallExpr{Name: "head", Args: []cypher.Expr{cypher.VarExpr{Name: "unknown"}}}}}, vars: known},
		{expression: cypher.ListExpr{}, vars: known},
		{expression: cypher.LitExpr{Val: "not a list"}, vars: known},
		{expression: cypher.CallExpr{Name: "collect", Args: []cypher.Expr{cypher.LitExpr{Val: 1}}}, vars: known},
		{expression: cypher.ListExpr{Elems: []cypher.Expr{cypher.VarExpr{Name: "missing"}}}, vars: known},
		{expression: cypher.ListExpr{Elems: []cypher.Expr{cypher.VarExpr{Name: "n"}, cypher.VarExpr{Name: "other"}}}, vars: map[string]privilegeRequirement{"n": known["n"], "other": {EntityKind: "NODE", Element: "Robot"}}, want: privilegeRequirement{EntityKind: "NODE", Element: "*"}, ok: true},
		{expression: cypher.ListCompExpr{Var: "item", In: cypher.ListExpr{Elems: []cypher.Expr{cypher.VarExpr{Name: "n"}, cypher.VarExpr{Name: "other"}}}, Result: cypher.VarExpr{Name: "item"}}, vars: map[string]privilegeRequirement{"n": known["n"], "other": {EntityKind: "NODE", Element: "Robot"}}, want: privilegeRequirement{EntityKind: "NODE", Element: "*"}, ok: true},
		{expression: cypher.ListCompExpr{Var: "item", In: cypher.ListExpr{Elems: []cypher.Expr{cypher.VarExpr{Name: "n"}}}, Result: cypher.VarExpr{Name: "item"}}, vars: known, want: known["n"], ok: true},
		{expression: cypher.ListCompExpr{In: cypher.ListExpr{Elems: []cypher.Expr{cypher.VarExpr{Name: "n"}}}, Result: cypher.VarExpr{Name: "n"}}, vars: known},
		{expression: cypher.PatternCompExpr{Pattern: cypher.Pattern{Elements: []cypher.PatternElem{cypher.NodeElem{Var: "m", Labels: []string{"Person"}}}}, Result: cypher.VarExpr{Name: "m"}}, want: known["n"], ok: true},
		{expression: cypher.PatternCompExpr{Pattern: cypher.Pattern{Elements: []cypher.PatternElem{cypher.NodeElem{}, cypher.NodeElem{Var: "n", Labels: []string{"Person"}}}}, Result: cypher.VarExpr{Name: "n"}}, vars: known, want: known["n"], ok: true},
		{expression: cypher.PatternCompExpr{Pattern: cypher.Pattern{Elements: []cypher.PatternElem{cypher.NodeElem{Var: "m", Labels: []string{"Person"}}, cypher.RelElem{Var: "r", Types: []string{"KNOWS"}}, cypher.NodeElem{Var: "other", Labels: []string{"Robot"}}}}, Result: cypher.VarExpr{Name: "r"}}, want: privilegeRequirement{EntityKind: "RELATIONSHIP", Element: "KNOWS"}, ok: true},
		{expression: cypher.PatternCompExpr{Pattern: cypher.Pattern{
			Prefix:     &cypher.Pattern{Elements: []cypher.PatternElem{cypher.NodeElem{Var: "root", Labels: []string{"Person"}}}},
			Quantified: &cypher.QuantifiedPattern{Pattern: cypher.Pattern{Elements: []cypher.PatternElem{cypher.NodeElem{Var: "a", Labels: []string{"Person"}}, cypher.RelElem{Var: "r", Types: []string{"KNOWS"}}, cypher.NodeElem{Var: "b", Labels: []string{"Person"}}}}},
			Elements:   []cypher.PatternElem{cypher.NodeElem{Var: "tail", Labels: []string{"Company"}}},
		}, Result: cypher.VarExpr{Name: "root"}}, want: privilegeRequirement{EntityKind: "NODE", Element: "Person"}, ok: true},
		{expression: cypher.PatternCompExpr{Pattern: cypher.Pattern{
			Prefix:     &cypher.Pattern{Elements: []cypher.PatternElem{cypher.NodeElem{Var: "root", Labels: []string{"Person"}}}},
			Quantified: &cypher.QuantifiedPattern{Pattern: cypher.Pattern{Elements: []cypher.PatternElem{cypher.NodeElem{Var: "a", Labels: []string{"Person"}}, cypher.RelElem{Var: "r", Types: []string{"KNOWS"}}, cypher.NodeElem{Var: "b", Labels: []string{"Person"}}}}},
			Elements:   []cypher.PatternElem{cypher.NodeElem{Var: "tail", Labels: []string{"Company"}}},
		}, Result: cypher.VarExpr{Name: "b"}}, want: privilegeRequirement{}, ok: false},
		{expression: cypher.PatternCompExpr{Pattern: cypher.Pattern{
			Quantified: &cypher.QuantifiedPattern{Pattern: cypher.Pattern{Elements: []cypher.PatternElem{cypher.NodeElem{Var: "a", Labels: []string{"Person"}}, cypher.RelElem{Var: "r", Types: []string{"KNOWS"}}, cypher.NodeElem{Var: "b", Labels: []string{"Person"}}}}},
		}, Result: cypher.CallExpr{Name: "head", Args: []cypher.Expr{cypher.VarExpr{Name: "b"}}}}, lists: map[string]privilegeRequirement{"outerList": known["n"]}, want: privilegeRequirement{EntityKind: "NODE", Element: "Person"}, ok: true},
		{expression: cypher.PatternCompExpr{Pattern: cypher.Pattern{
			Quantified: &cypher.QuantifiedPattern{Pattern: cypher.Pattern{Elements: []cypher.PatternElem{cypher.NodeElem{Var: "a", Labels: []string{"Person"}}, cypher.RelElem{Var: "r", Types: []string{"KNOWS"}}, cypher.NodeElem{Var: "a", Labels: []string{"Robot"}}}}},
		}, Result: cypher.CallExpr{Name: "head", Args: []cypher.Expr{cypher.VarExpr{Name: "a"}}}}, want: privilegeRequirement{EntityKind: "NODE", Element: "*"}, ok: true},
		{expression: cypher.PatternCompExpr{Pattern: cypher.Pattern{
			Quantified: &cypher.QuantifiedPattern{Pattern: cypher.Pattern{
				Elements:   []cypher.PatternElem{cypher.NodeElem{Var: "a", Labels: []string{"Person"}}},
				Quantified: &cypher.QuantifiedPattern{Pattern: cypher.Pattern{Elements: []cypher.PatternElem{cypher.NodeElem{Var: "a", Labels: []string{"Robot"}}}}},
			}},
		}, Result: cypher.CallExpr{Name: "head", Args: []cypher.Expr{cypher.VarExpr{Name: "a"}}}}, want: privilegeRequirement{}, ok: false},
		{expression: cypher.PatternCompExpr{Pattern: cypher.Pattern{
			Quantified: &cypher.QuantifiedPattern{Pattern: cypher.Pattern{Elements: []cypher.PatternElem{cypher.NodeElem{Var: "a", Labels: []string{"Person"}}, cypher.RelElem{Var: "r", Types: []string{"KNOWS"}}, cypher.NodeElem{Var: "b", Labels: []string{"Person"}}}}},
		}, Result: cypher.CallExpr{Name: "last", Args: []cypher.Expr{cypher.VarExpr{Name: "r"}}}}, want: privilegeRequirement{EntityKind: "RELATIONSHIP", Element: "KNOWS"}, ok: true},
		{expression: cypher.PatternCompExpr{Pattern: cypher.Pattern{
			Prefix: &cypher.Pattern{Elements: []cypher.PatternElem{cypher.NodeElem{Var: "root", Labels: []string{"Person"}}}},
			Quantified: &cypher.QuantifiedPattern{Pattern: cypher.Pattern{
				Prefix:     &cypher.Pattern{Elements: []cypher.PatternElem{cypher.NodeElem{Var: "groupPrefix"}, cypher.NodeElem{}}},
				Quantified: &cypher.QuantifiedPattern{Pattern: cypher.Pattern{Elements: []cypher.PatternElem{cypher.RelElem{Var: "nestedGroup"}, cypher.RelElem{}}}},
				Elements:   []cypher.PatternElem{cypher.NodeElem{Var: "groupSuffix"}},
			}},
			Elements: []cypher.PatternElem{cypher.NodeElem{Var: "tail", Labels: []string{"Company"}}},
		}, Result: cypher.VarExpr{Name: "root"}}, want: privilegeRequirement{EntityKind: "NODE", Element: "Person"}, ok: true},
		{expression: cypher.PatternCompExpr{Pattern: cypher.Pattern{
			Quantified: &cypher.QuantifiedPattern{Pattern: cypher.Pattern{Quantified: &cypher.QuantifiedPattern{Pattern: cypher.Pattern{Elements: []cypher.PatternElem{cypher.NodeElem{Var: "nestedGroup", Labels: []string{"Person"}}}}}}},
		}, Result: cypher.CallExpr{Name: "head", Args: []cypher.Expr{cypher.VarExpr{Name: "nestedGroup"}}}}, want: privilegeRequirement{}, ok: false},
		{expression: cypher.PatternCompExpr{Pattern: cypher.Pattern{
			Prefix:     &cypher.Pattern{Elements: []cypher.PatternElem{cypher.NodeElem{Var: "b", Labels: []string{"Person"}}}},
			Quantified: &cypher.QuantifiedPattern{Pattern: cypher.Pattern{Elements: []cypher.PatternElem{cypher.NodeElem{Var: "b", Labels: []string{"Robot"}}}}},
		}, Result: cypher.VarExpr{Name: "b"}}, vars: known, want: privilegeRequirement{}, ok: false},
		{expression: cypher.ListExpr{Elems: []cypher.Expr{cypher.VarExpr{Name: "n"}, cypher.VarExpr{Name: "edge"}}}, vars: map[string]privilegeRequirement{"n": known["n"], "edge": {EntityKind: "RELATIONSHIP", Element: "KNOWS"}}, want: privilegeRequirement{EntityKind: "ELEMENT", Element: "*"}, ok: true},
	} {
		got, ok := cypher25EntityListElementSelector(test.expression, test.vars, test.lists)
		if got != test.want || ok != test.ok {
			t.Errorf("cypher25EntityListElementSelector(%#v) = (%#v, %v), want (%#v, %v)", test.expression, got, ok, test.want, test.ok)
		}
	}
	if got := cypher25EntityListBindings(cypher.LetClause{Items: []cypher.ReturnItem{
		{Expr: cypher.ListExpr{Elems: []cypher.Expr{cypher.VarExpr{Name: "n"}}}, Alias: "nodes"},
		{Expr: cypher.VarExpr{Name: "nodes"}, Alias: "moreNodes"},
		{Expr: cypher.VarExpr{Name: "n"}},
		{Expr: cypher.LitExpr{Val: 1}, Alias: "scalar"},
	}}, known, nil); !reflect.DeepEqual(got, map[string]privilegeRequirement{"nodes": known["n"]}) {
		t.Errorf("cypher25EntityListBindings = %#v, want just literal-list binding", got)
	}
	if got := cypher25EntityListBindings(cypher.ReturnClause{}, known, nil); len(got) != 0 {
		t.Errorf("RETURN without entity-list provenance produced bindings %#v", got)
	}
	if got := cypher25EntityListBindings(cypher.MatchClause{}, known, nil); len(got) != 0 {
		t.Errorf("unsupported clause produced entity-list bindings %#v", got)
	}
	withProjection := cypher.WithClause{Projection: cypher.Projection{Items: []cypher.ReturnItem{
		{Expr: cypher.VarExpr{Name: "n"}, Alias: "alias"},
	}}}
	if got := cypher25EntityAliasBindings(withProjection, known, nil); !reflect.DeepEqual(got, map[string]privilegeRequirement{"alias": known["n"]}) {
		t.Errorf("WITH entity alias bindings = %#v", got)
	}
	if got := cypher25EntityAliasBindings(cypher.WithClause{Projection: cypher.Projection{Items: []cypher.ReturnItem{
		{Expr: cypher.VarExpr{Name: "n"}},
		{Expr: cypher.LitExpr{Val: 1}},
	}}}, known, nil); !reflect.DeepEqual(got, map[string]privilegeRequirement{"n": known["n"]}) {
		t.Errorf("WITH passthrough and scalar entity bindings = %#v", got)
	}
	if got := cypher25EntityAliasBindings(cypher.WithClause{Projection: cypher.Projection{Star: true}}, known, nil); !reflect.DeepEqual(got, known) {
		t.Errorf("WITH * entity bindings = %#v, want %#v", got, known)
	}
	withList := cypher.WithClause{Projection: cypher.Projection{Items: []cypher.ReturnItem{
		{Expr: cypher.ListExpr{Elems: []cypher.Expr{cypher.VarExpr{Name: "n"}}}, Alias: "people"},
	}}}
	if got := cypher25EntityListBindings(withList, known, nil); !reflect.DeepEqual(got, map[string]privilegeRequirement{"people": known["n"]}) {
		t.Errorf("WITH entity list bindings = %#v", got)
	}
	if got := cypher25EntityListBindings(cypher.WithClause{Projection: cypher.Projection{Star: true}}, nil, map[string]privilegeRequirement{"people": known["n"]}); !reflect.DeepEqual(got, map[string]privilegeRequirement{"people": known["n"]}) {
		t.Errorf("WITH * entity-list bindings = %#v", got)
	}
	pathLists := map[string]privilegeRequirement{
		cypher25PathEntityListKey("p", "nodes"):         known["n"],
		cypher25PathEntityListKey("p", "relationships"): {EntityKind: "RELATIONSHIP", Element: "KNOWS"},
	}
	wantRenamedPathLists := map[string]privilegeRequirement{
		cypher25PathEntityListKey("q", "nodes"):         known["n"],
		cypher25PathEntityListKey("q", "relationships"): {EntityKind: "RELATIONSHIP", Element: "KNOWS"},
	}
	if got := cypher25EntityListBindings(cypher.ReturnClause{Projection: cypher.Projection{Items: []cypher.ReturnItem{{Expr: cypher.VarExpr{Name: "p"}, Alias: "q"}}}}, nil, pathLists); !reflect.DeepEqual(got, wantRenamedPathLists) {
		t.Errorf("RETURN path alias bindings = %#v, want %#v", got, wantRenamedPathLists)
	}
	if got := cypher25EntityListBindings(cypher.ReturnClause{Projection: cypher.Projection{Star: true}}, nil, pathLists); !reflect.DeepEqual(got, pathLists) {
		t.Errorf("RETURN * entity-list bindings = %#v, want %#v", got, pathLists)
	}
}

func TestMapProjectionAuthorizationCollectsShorthandAndAllPropertyReads(t *testing.T) {
	for _, test := range []struct {
		query    string
		property string
	}{
		{query: `MATCH (n:Person) RETURN n{.secret}`, property: "secret"},
		{query: `MATCH (n:Person) RETURN n{.*}`, property: "*"},
	} {
		parsed, err := cypher.Parse(test.query)
		if err != nil {
			t.Fatalf("parse %q: %v", test.query, err)
		}
		want := privilegeRequirement{Scope: "GRAPH", Action: "READ", EntityKind: "NODE", Element: "Person", Property: test.property}
		found := false
		for _, requirement := range queryPrivilegeRequirements(parsed, test.query, nil) {
			if requirement == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("map projection %q omitted property READ requirement %#v", test.query, want)
		}
	}
}

func TestInlinePatternPredicatesRequirePropertyReadPrivileges(t *testing.T) {
	queryText := `MATCH (n:Person WHERE n.age > 18)-[r:KNOWS WHERE r.since > 2000]->() RETURN n`
	parsed, err := cypher.Parse(queryText)
	if err != nil {
		t.Fatalf("parse inline pattern predicate: %v", err)
	}
	requirements := queryPrivilegeRequirements(parsed, queryText, nil)
	for _, want := range []privilegeRequirement{
		{Scope: "GRAPH", Action: "READ", EntityKind: "NODE", Element: "Person", Property: "age"},
		{Scope: "GRAPH", Action: "READ", EntityKind: "RELATIONSHIP", Element: "KNOWS", Property: "since"},
	} {
		if !slices.Contains(requirements, want) {
			t.Errorf("inline predicate omitted property READ requirement %#v: %#v", want, requirements)
		}
	}
	prefixedQuantified := `MATCH (s:Start) ((a:Person WHERE a.age > 18)-[r:KNOWS WHERE r.since > 2000]->(b:Person))+ RETURN s`
	prefixedQuery, err := cypher.Parse(prefixedQuantified)
	if err != nil {
		t.Fatalf("parse prefixed quantified path: %v", err)
	}
	prefixedRequirements := queryPrivilegeRequirements(prefixedQuery, prefixedQuantified, nil)
	for _, want := range []privilegeRequirement{
		{Scope: "GRAPH", Action: "TRAVERSE", EntityKind: "NODE", Element: "Start"},
		{Scope: "GRAPH", Action: "TRAVERSE", EntityKind: "NODE", Element: "Person"},
		{Scope: "GRAPH", Action: "TRAVERSE", EntityKind: "RELATIONSHIP", Element: "KNOWS"},
		{Scope: "GRAPH", Action: "READ", EntityKind: "NODE", Element: "Person", Property: "age"},
		{Scope: "GRAPH", Action: "READ", EntityKind: "RELATIONSHIP", Element: "KNOWS", Property: "since"},
	} {
		if !slices.Contains(prefixedRequirements, want) {
			t.Errorf("quantified-prefix authorization omitted requirement %#v: %#v", want, prefixedRequirements)
		}
	}
	server := &Server{
		users: map[string]User{"alice": {Roles: []string{"pattern_reader"}}},
		rolePrivileges: map[string][]Privilege{"pattern_reader": {
			{Effect: "GRANT", Scope: "DATABASE", Action: "ACCESS", Graph: "gql"},
			{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "gql", EntityKind: "NODE", Elements: []string{"*"}},
			{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "gql", EntityKind: "RELATIONSHIP", Elements: []string{"KNOWS"}},
		}},
	}
	requester := &connState{principal: "alice", roles: []string{"pattern_reader"}, database: "gql"}
	if err := server.authorizeQuery(requester, queryText); err != nil {
		t.Fatalf("scoped traversal should let property filtering mask inline pattern reads: %v", err)
	}
	server.rolePrivileges["pattern_reader"] = append(server.rolePrivileges["pattern_reader"],
		Privilege{Effect: "GRANT", Scope: "GRAPH", Action: "READ", Graph: "gql", EntityKind: "NODE", Elements: []string{"Person"}, Properties: []string{"age"}},
		Privilege{Effect: "GRANT", Scope: "GRAPH", Action: "READ", Graph: "gql", EntityKind: "RELATIONSHIP", Elements: []string{"KNOWS"}, Properties: []string{"since"}},
	)
	if err := server.authorizeQuery(requester, queryText); err != nil {
		t.Fatalf("inline pattern predicate rejected after all READ grants: %v", err)
	}
	patternPredicateQuery := `MATCH (n:Person) WHERE (n)-[r:KNOWS WHERE r.since > 2000]->(m:Secret) RETURN n`
	patternPredicate, err := cypher.Parse(patternPredicateQuery)
	if err != nil {
		t.Fatalf("parse pattern-expression predicate: %v", err)
	}
	patternRequirements := queryPrivilegeRequirements(patternPredicate, patternPredicateQuery, nil)
	for _, want := range []privilegeRequirement{
		{Scope: "GRAPH", Action: "TRAVERSE", EntityKind: "NODE", Element: "Secret"},
		{Scope: "GRAPH", Action: "TRAVERSE", EntityKind: "RELATIONSHIP", Element: "KNOWS"},
		{Scope: "GRAPH", Action: "READ", EntityKind: "RELATIONSHIP", Element: "KNOWS", Property: "since"},
	} {
		if !slices.Contains(patternRequirements, want) {
			t.Errorf("pattern-expression predicate omitted requirement %#v: %#v", want, patternRequirements)
		}
	}
	quantified := `MATCH ((a:Person WHERE a.age > 18)-[r:KNOWS WHERE r.since > 2000]->(b:Person))+ RETURN a, r`
	quantifiedQuery, err := cypher.Parse(quantified)
	if err != nil {
		t.Fatalf("parse quantified inline pattern predicates: %v", err)
	}
	quantifiedRequirements := queryPrivilegeRequirements(quantifiedQuery, quantified, nil)
	for _, want := range []privilegeRequirement{
		{Scope: "GRAPH", Action: "READ", EntityKind: "NODE", Element: "Person", Property: "age"},
		{Scope: "GRAPH", Action: "READ", EntityKind: "RELATIONSHIP", Element: "KNOWS", Property: "since"},
	} {
		if !slices.Contains(quantifiedRequirements, want) {
			t.Errorf("quantified inline predicate omitted property READ requirement %#v: %#v", want, quantifiedRequirements)
		}
	}
}

func TestWriteWithUnreadablePatternPropertyUsesRuntimeMask(t *testing.T) {
	queryText := `MATCH (n:Person {runId: $runId}) SET n.status = 'updated' RETURN count(n)`
	parsed, err := cypher.Parse(queryText)
	if err != nil {
		t.Fatalf("parse pattern property-map write: %v", err)
	}
	requirements := queryPrivilegeRequirements(parsed, queryText, cypher.Params{"runId": "test"})
	want := []privilegeRequirement{
		{Scope: "GRAPH", Action: "TRAVERSE", EntityKind: "NODE", Element: "Person"},
		{Scope: "GRAPH", Action: "READ", EntityKind: "NODE", Element: "Person", Property: "runId"},
		{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "status"},
	}
	for _, requirement := range want {
		if !slices.Contains(requirements, requirement) {
			t.Errorf("pattern-property write omitted requirement %#v: %#v", requirement, requirements)
		}
	}
	server := &Server{rolePrivileges: map[string][]Privilege{"writer": {
		{Effect: "GRANT", Scope: "GRAPH", Graph: "gql", Action: "TRAVERSE", EntityKind: "NODE", Elements: []string{"Person"}},
		{Effect: "GRANT", Scope: "GRAPH", Graph: "gql", Action: "SET PROPERTY", EntityKind: "NODE", Elements: []string{"Person"}, Properties: []string{"status"}},
	}}}
	allowed, explicit := server.privilegeDecision(&connState{principal: "alice", roles: []string{"writer"}, database: "gql"}, parsed, queryText, cypher.Params{"runId": "test"})
	if !queryHasWriteOutsideRoutedSubqueries(parsed) || queryHasMergeClause(parsed) {
		t.Fatalf("fixture query classification: writes=%v merge=%v", queryHasWriteOutsideRoutedSubqueries(parsed), queryHasMergeClause(parsed))
	}
	if !allowed || !explicit {
		t.Fatalf("write with a hidden pattern property = allowed:%v explicit:%v; want both true", allowed, explicit)
	}
}

func TestDynamicPatternPropertyReadSelectorsFailClosed(t *testing.T) {
	for _, test := range []struct {
		query  string
		params cypher.Params
		want   privilegeRequirement
	}{
		{
			query: `MATCH (n:$(label) {runId: 1}) SET n.status = 'updated'`,
			want:  privilegeRequirement{Scope: "GRAPH", Action: "READ", EntityKind: "NODE", Element: "*", Property: "runId"},
		},
		{
			query: `MATCH ()-[r:$(type) {since: 1}]->() SET r.status = 'updated'`,
			want:  privilegeRequirement{Scope: "GRAPH", Action: "READ", EntityKind: "RELATIONSHIP", Element: "*", Property: "since"},
		},
		{
			query: `MATCH (n:$(label)|Person {runId: 1}) SET n.status = 'updated'`,
			want:  privilegeRequirement{Scope: "GRAPH", Action: "READ", EntityKind: "NODE", Element: "*", Property: "runId"},
		},
		{
			query:  `MATCH (n:$($label) {runId: 1}) SET n.status = 'updated'`,
			params: cypher.Params{"label": "Person"},
			want:   privilegeRequirement{Scope: "GRAPH", Action: "READ", EntityKind: "NODE", Element: "Person", Property: "runId"},
		},
		{
			query:  `MATCH ()-[r:$($type) {since: 1}]->() SET r.status = 'updated'`,
			params: cypher.Params{"type": "KNOWS"},
			want:   privilegeRequirement{Scope: "GRAPH", Action: "READ", EntityKind: "RELATIONSHIP", Element: "KNOWS", Property: "since"},
		},
	} {
		parsed, err := cypher.Parse(test.query)
		if err != nil {
			t.Fatalf("parse %q: %v", test.query, err)
		}
		requirements := queryPrivilegeRequirements(parsed, test.query, test.params)
		if !slices.Contains(requirements, test.want) {
			t.Errorf("dynamic pattern omitted fail-closed READ requirement %#v: %#v", test.want, requirements)
		}
	}
}

func TestQueryHasMergeClauseTraversesNestedQueryForms(t *testing.T) {
	merge := &cypher.Query{Clauses: []cypher.Clause{cypher.MergeClause{}}}
	plain := &cypher.Query{Clauses: []cypher.Clause{cypher.ReturnClause{}}}
	tests := []struct {
		name  string
		query *cypher.Query
		want  bool
	}{
		{name: "nil", want: false},
		{name: "plain", query: plain, want: false},
		{name: "direct", query: merge, want: true},
		{name: "subquery", query: &cypher.Query{Clauses: []cypher.Clause{cypher.SubqueryClause{Clauses: merge.Clauses}}}, want: true},
		{name: "foreach", query: &cypher.Query{Clauses: []cypher.Clause{cypher.ForeachClause{Updates: merge.Clauses}}}, want: true},
		{name: "conditional branch", query: &cypher.Query{Clauses: []cypher.Clause{cypher.ConditionalClause{Branches: []cypher.ConditionalBranch{{Query: merge}}}}}, want: true},
		{name: "conditional else", query: &cypher.Query{Clauses: []cypher.Clause{cypher.ConditionalClause{Else: merge}}}, want: true},
		{name: "union left", query: &cypher.Query{UnionLeft: merge}, want: true},
		{name: "union right", query: &cypher.Query{Union: merge}, want: true},
		{name: "next query", query: &cypher.Query{NextQuery: merge}, want: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := queryHasMergeClause(test.query); got != test.want {
				t.Fatalf("queryHasMergeClause() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestGraphWritePrivilegeRequirementsRetainLabelAndRelationshipSelectors(t *testing.T) {
	for _, test := range []struct {
		query    string
		want     privilegeRequirement
		unwanted privilegeRequirement
	}{
		{
			query:    `MATCH (n:Person) SET n:Employee`,
			want:     privilegeRequirement{Scope: "GRAPH", Action: "SET LABEL", EntityKind: "NODE", Element: "Employee", TargetElement: "Person"},
			unwanted: privilegeRequirement{Scope: "GRAPH", Action: "SET LABEL", EntityKind: "NODE", Element: "Employee"},
		},
		{
			query:    `MATCH (n:Person) REMOVE n:Employee`,
			want:     privilegeRequirement{Scope: "GRAPH", Action: "REMOVE LABEL", EntityKind: "NODE", Element: "Employee", TargetElement: "Person"},
			unwanted: privilegeRequirement{Scope: "GRAPH", Action: "REMOVE LABEL", EntityKind: "NODE", Element: "Employee"},
		},
		{
			query:    `MATCH (a:Person)-[r:KNOWS]->(a) RETURN r.since`,
			want:     privilegeRequirement{Scope: "GRAPH", Action: "TRAVERSE", EntityKind: "NODE", Element: "Person"},
			unwanted: privilegeRequirement{Scope: "GRAPH", Action: "TRAVERSE", EntityKind: "NODE", Element: "*"},
		},
		{
			query: `CREATE (n:Person {name: 'Ada'})`,
			want:  privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "name"},
		},
		{
			query: `CREATE ()-[r:KNOWS {since: 1}]->()`,
			want:  privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "RELATIONSHIP", Element: "KNOWS", Property: "since"},
		},
		{
			query: `MATCH (n:Person) FOREACH (item IN [1] | SET n.name = 'Ada')`,
			want:  privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "name"},
		},
	} {
		parsed, err := cypher.Parse(test.query)
		if err != nil {
			t.Fatalf("parse %q: %v", test.query, err)
		}
		requirements := queryPrivilegeRequirements(parsed, test.query, nil)
		if !slices.Contains(requirements, test.want) {
			t.Errorf("%q omitted scoped requirement %#v: %#v", test.query, test.want, requirements)
		}
		if slices.Contains(requirements, test.unwanted) {
			t.Errorf("%q widened a repeated/target selector to %#v: %#v", test.query, test.unwanted, requirements)
		}
	}
}

func TestCreatePatternPropertyRequirementsCoverStaticAndDynamicSelectors(t *testing.T) {
	cases := []struct {
		name   string
		query  string
		params cypher.Params
		want   privilegeRequirement
	}{
		{"static node", `CREATE (n:Person {name: 'Ada'})`, nil, privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "name"}},
		{"static relationship", `CREATE ()-[r:KNOWS {since: 1}]->()`, nil, privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "RELATIONSHIP", Element: "KNOWS", Property: "since"}},
		{"node with a parameter map", `CREATE (n:Person $props)`, cypher.Params{"props": map[string]any{"name": "Ada"}}, privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "name"}},
		{"relationship with a parameter map", `CREATE ()-[r:KNOWS $props]->()`, cypher.Params{"props": map[string]any{"since": int64(1)}}, privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "RELATIONSHIP", Element: "KNOWS", Property: "since"}},
		{"unknown parameter map", `CREATE (n:Person $props)`, nil, privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "*"}},
		{"unlabeled node wildcard", `CREATE (n {name: 'Ada'})`, nil, privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "*", Property: "name"}},
		{"unresolved dynamic label expression", `CREATE (n:$(label) {name: 'Ada'})`, cypher.Params{"label": "Person"}, privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "*", Property: "name"}},
		{"unresolved dynamic label wildcard", `CREATE (n:$(label) {name: 'Ada'})`, nil, privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "*", Property: "name"}},
		{"complex dynamic label wildcard", `WITH $label AS label CREATE (n:Person|$(label) {name: 'Ada'})`, cypher.Params{"label": "Actor"}, privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "*", Property: "name"}},
		{"unresolved dynamic relationship expression", `CREATE ()-[r:$(typ) {since: 1}]->()`, cypher.Params{"typ": "KNOWS"}, privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "RELATIONSHIP", Element: "*", Property: "since"}},
		{"unresolved dynamic relationship wildcard", `CREATE ()-[r:$(typ) {since: 1}]->()`, nil, privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "RELATIONSHIP", Element: "*", Property: "since"}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			parsed, err := cypher.Parse(test.query)
			if err != nil {
				t.Fatalf("parse %q: %v", test.query, err)
			}
			var create cypher.CreateClause
			for _, clause := range parsed.Clauses {
				if value, ok := clause.(cypher.CreateClause); ok {
					create = value
					break
				}
			}
			if len(create.Patterns) == 0 {
				t.Fatalf("%q did not parse a CREATE pattern", test.query)
			}
			got := createPatternPropertyRequirements(create.Patterns[0], test.params)
			if !slices.Contains(got, test.want) {
				t.Errorf("%q requirements = %#v; missing %#v", test.query, got, test.want)
			}
		})
	}
	knownDynamic := cypher.Pattern{Elements: []cypher.PatternElem{
		cypher.NodeElem{DynamicLabels: []cypher.Expr{cypher.LitExpr{Val: "Person"}}, Props: map[string]cypher.Expr{"name": cypher.LitExpr{Val: "Ada"}}},
		cypher.RelElem{DynamicTypes: []cypher.Expr{cypher.LitExpr{Val: "KNOWS"}}, Props: map[string]cypher.Expr{"since": cypher.LitExpr{Val: int64(1)}}},
	}}
	for _, want := range []privilegeRequirement{
		{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "name"},
		{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "RELATIONSHIP", Element: "KNOWS", Property: "since"},
	} {
		if got := createPatternPropertyRequirements(knownDynamic, nil); !slices.Contains(got, want) {
			t.Errorf("known dynamic token requirements = %#v; missing %#v", got, want)
		}
	}
	complexDynamic := cypher.Pattern{Elements: []cypher.PatternElem{cypher.NodeElem{
		LabelExpr: &cypher.LabelExpr{Op: "or", Left: &cypher.LabelExpr{Op: "name", Name: "Person"}, Right: &cypher.LabelExpr{Op: "dynamic", Dynamic: cypher.LitExpr{Val: "Actor"}}},
		Props:     map[string]cypher.Expr{"name": cypher.LitExpr{Val: "Ada"}},
	}}}
	wildcard := privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "*", Property: "name"}
	if got := createPatternPropertyRequirements(complexDynamic, nil); !slices.Contains(got, wildcard) {
		t.Fatalf("complex dynamic-label requirements = %#v; want wildcard %#v", got, wildcard)
	}
	inner := cypher.Pattern{Elements: []cypher.PatternElem{cypher.NodeElem{Labels: []string{"Person"}, Props: map[string]cypher.Expr{"name": cypher.LitExpr{Val: "Ada"}}}}}
	nested := cypher.Pattern{Prefix: &inner, Quantified: &cypher.QuantifiedPattern{Pattern: inner}}
	want := privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "name"}
	if got := createPatternPropertyRequirements(nested, nil); !slices.Contains(got, want) || len(got) != 1 {
		t.Fatalf("prefix/quantified recursive requirements = %#v; want one deduplicated %#v", got, want)
	}
}

func TestNewSchemaTokenPrivilegeRequirementsIgnoreUnavailableDatabase(t *testing.T) {
	query, err := cypher.Parse(`CREATE (n:FreshLabel {freshProperty: 'value'})`)
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{}
	got := server.newSchemaTokenPrivilegeRequirements(&connState{database: "gql"}, query, nil, "gql", queryPrivilegeRequirements(query, "", nil))
	if len(got) != 0 {
		t.Fatalf("schema-token requirements without an opened database = %#v, want none", got)
	}
}

func TestNewNodeLabelTokenRequiresWildcardGraphCreate(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.Query(`CREATE (:ExistingLabel)`); err != nil {
		t.Fatal(err)
	}
	server := &Server{db: database}
	query, err := cypher.Parse(`CREATE (:FreshLabel)`)
	if err != nil {
		t.Fatal(err)
	}
	got := server.newSchemaTokenPrivilegeRequirements(&connState{database: "gql"}, query, nil, "gql", queryPrivilegeRequirements(query, "", nil))
	want := []privilegeRequirement{
		{Scope: "DATABASE", Action: "CREATE NEW LABEL"},
		{Scope: "GRAPH", Action: "CREATE", EntityKind: "NODE", Element: "*"},
	}
	for _, requirement := range want {
		if !slices.Contains(got, requirement) {
			t.Errorf("fresh node label omitted authorization requirement %#v: got %#v", requirement, got)
		}
	}
	knownQuery, err := cypher.Parse(`CREATE (:ExistingLabel)`)
	if err != nil {
		t.Fatal(err)
	}
	known := server.newSchemaTokenPrivilegeRequirements(&connState{database: "gql"}, knownQuery, nil, "gql", queryPrivilegeRequirements(knownQuery, "", nil))
	if len(known) != 0 {
		t.Fatalf("known node label unexpectedly requires new-token privileges: %#v", known)
	}
	setQuery, err := cypher.Parse(`MATCH (n:ExistingLabel) SET n:FreshSetLabel`)
	if err != nil {
		t.Fatal(err)
	}
	setGraphRequirements := queryPrivilegeRequirements(setQuery, "", nil)
	setRequirements := server.newSchemaTokenPrivilegeRequirements(&connState{database: "gql"}, setQuery, nil, "gql", setGraphRequirements)
	if !slices.Contains(setRequirements, privilegeRequirement{Scope: "DATABASE", Action: "CREATE NEW LABEL"}) {
		t.Fatalf("fresh SET LABEL omitted database token requirement: %#v", setRequirements)
	}
	if slices.Contains(setRequirements, privilegeRequirement{Scope: "GRAPH", Action: "CREATE", EntityKind: "NODE", Element: "*"}) {
		t.Fatalf("fresh SET LABEL incorrectly required wildcard graph CREATE: %#v", setRequirements)
	}
	wildcardSetLabel := privilegeRequirement{Scope: "GRAPH", Action: "SET LABEL", EntityKind: "NODE", Element: "*", TargetElement: "ExistingLabel"}
	exactSetLabel := privilegeRequirement{Scope: "GRAPH", Action: "SET LABEL", EntityKind: "NODE", Element: "FreshSetLabel", TargetElement: "ExistingLabel"}
	if !slices.Contains(setGraphRequirements, wildcardSetLabel) || slices.Contains(setGraphRequirements, exactSetLabel) {
		t.Fatalf("fresh SET LABEL graph requirements = %#v; want wildcard SET LABEL and no ineffective exact-label selector", setGraphRequirements)
	}
	mixedQuery, err := cypher.Parse(`MATCH (n:ExistingLabel) SET n:FreshSetLabel CREATE (:FreshCreateLabel)`)
	if err != nil {
		t.Fatal(err)
	}
	mixed := server.newSchemaTokenPrivilegeRequirements(&connState{database: "gql"}, mixedQuery, nil, "gql", queryPrivilegeRequirements(mixedQuery, "", nil))
	if !slices.Contains(mixed, privilegeRequirement{Scope: "GRAPH", Action: "CREATE", EntityKind: "NODE", Element: "*"}) {
		t.Fatalf("later fresh CREATE label was missed after a SET LABEL token: %#v", mixed)
	}
	severalQuery, err := cypher.Parse(`CREATE (:FreshCreateLabel), (:AnotherFreshCreateLabel)`)
	if err != nil {
		t.Fatal(err)
	}
	several := server.newSchemaTokenPrivilegeRequirements(&connState{database: "gql"}, severalQuery, nil, "gql", queryPrivilegeRequirements(severalQuery, "", nil))
	wildcardCreate := privilegeRequirement{Scope: "GRAPH", Action: "CREATE", EntityKind: "NODE", Element: "*"}
	wildcardCreateCount := 0
	for _, requirement := range several {
		if requirement == wildcardCreate {
			wildcardCreateCount++
		}
	}
	if wildcardCreateCount != 1 {
		t.Fatalf("multiple fresh labels require one deduplicated wildcard graph grant, got %#v", several)
	}
}

func TestUnknownPropertyTokenDoesNotUseExactGraphPrivilege(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.Query(`CREATE (:Person)`); err != nil {
		t.Fatal(err)
	}
	server := &Server{db: database}
	connection := &connState{database: "gql"}
	query, err := cypher.Parse(`MATCH (n:Person) SET n.freshProperty = 'value'`)
	if err != nil {
		t.Fatal(err)
	}
	graphRequirements := queryPrivilegeRequirements(query, "", nil)
	got := server.newSchemaTokenPrivilegeRequirements(connection, query, nil, "gql", graphRequirements)
	if !slices.Contains(got, privilegeRequirement{Scope: "DATABASE", Action: "CREATE NEW PROPERTY NAME"}) {
		t.Fatalf("unknown property token omitted database name privilege: %#v", got)
	}
	wildcardSet := privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "*"}
	if !slices.Contains(graphRequirements, wildcardSet) {
		t.Fatalf("unknown property token retained an exact selector instead of requiring wildcard SET PROPERTY: %#v", graphRequirements)
	}
	mapQuery, err := cypher.Parse(`MATCH (n:Person) SET n += $props`)
	if err != nil {
		t.Fatal(err)
	}
	mapParams := cypher.Params{"props": map[string]any{"freshMapProperty": "value"}}
	mapRequirements := queryPrivilegeRequirements(mapQuery, "", mapParams)
	mapTokenRequirements := server.newSchemaTokenPrivilegeRequirements(connection, mapQuery, mapParams, "gql", mapRequirements)
	if !slices.Contains(mapRequirements, wildcardSet) || !slices.Contains(mapTokenRequirements, privilegeRequirement{Scope: "DATABASE", Action: "CREATE NEW PROPERTY NAME"}) {
		t.Fatalf("unknown SET += parameter key requirements = graph %#v, schema %#v", mapRequirements, mapTokenRequirements)
	}
	if _, err := database.Query(`CALL db.createProperty('freshMapProperty')`); err != nil {
		t.Fatal(err)
	}
	mapRequirements = queryPrivilegeRequirements(mapQuery, "", mapParams)
	mapTokenRequirements = server.newSchemaTokenPrivilegeRequirements(connection, mapQuery, mapParams, "gql", mapRequirements)
	if !slices.Contains(mapRequirements, privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "freshMapProperty"}) {
		t.Fatalf("pre-created SET += parameter key did not retain its exact selector: %#v", mapRequirements)
	}
	if slices.Contains(mapTokenRequirements, privilegeRequirement{Scope: "DATABASE", Action: "CREATE NEW PROPERTY NAME"}) {
		t.Fatalf("pre-created SET += parameter key still needs database name management: %#v", mapTokenRequirements)
	}
	if _, err := database.Query(`CALL db.createProperty('freshProperty')`); err != nil {
		t.Fatal(err)
	}
	graphRequirements = queryPrivilegeRequirements(query, "", nil)
	got = server.newSchemaTokenPrivilegeRequirements(connection, query, nil, "gql", graphRequirements)
	exactSet := privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "freshProperty"}
	if !slices.Contains(graphRequirements, exactSet) {
		t.Fatalf("existing property token did not restore exact selector authorization: %#v", graphRequirements)
	}
	if slices.Contains(got, privilegeRequirement{Scope: "DATABASE", Action: "CREATE NEW PROPERTY NAME"}) {
		t.Fatalf("existing property token still requires name management: %#v", got)
	}
}

func TestConditionalQueryAuthorizationCoversSelectedBranch(t *testing.T) {
	queryText := `CYPHER 25 WHEN true THEN { CREATE (:Secret) RETURN 1 AS value } ELSE { CREATE (:Other) RETURN 2 AS value }`
	parsed, err := cypher.Parse(queryText)
	if err != nil {
		t.Fatalf("parse conditional write query: %v", err)
	}
	if !queryHasWriteOutsideRoutedSubqueries(parsed) {
		t.Fatal("write inside conditional branch was not classified as a write query")
	}
	requirements := queryPrivilegeRequirements(parsed, queryText, nil)
	want := privilegeRequirement{Scope: "GRAPH", Action: "CREATE", EntityKind: "NODE", Element: "Secret"}
	if !slices.Contains(requirements, want) {
		t.Fatalf("selected conditional branch omitted CREATE requirement %#v: %#v", want, requirements)
	}
	if unwanted := (privilegeRequirement{Scope: "GRAPH", Action: "CREATE", EntityKind: "NODE", Element: "Other"}); slices.Contains(requirements, unwanted) {
		t.Fatalf("unselected conditional branch imposed CREATE requirement %#v: %#v", unwanted, requirements)
	}
	server := &Server{
		users: map[string]User{"alice": {Roles: []string{"conditional_writer"}}},
		rolePrivileges: map[string][]Privilege{"conditional_writer": {
			{Effect: "GRANT", Scope: "DATABASE", Action: "ACCESS", Graph: "gql"},
			{Effect: "GRANT", Scope: "GRAPH", Action: "CREATE", Graph: "gql", EntityKind: "NODE", Elements: []string{"Secret"}},
		}},
	}
	requester := &connState{principal: "alice", roles: []string{"conditional_writer"}, database: "gql"}
	if err := server.authorizeQuery(requester, queryText); err != nil {
		t.Fatalf("selected conditional branch rejected despite its grant: %v", err)
	}
	server.rolePrivileges["conditional_writer"] = append(server.rolePrivileges["conditional_writer"],
		Privilege{Effect: "GRANT", Scope: "GRAPH", Action: "CREATE", Graph: "gql", EntityKind: "NODE", Elements: []string{"Other"}},
	)
	if err := server.authorizeQuery(requester, queryText); err != nil {
		t.Fatalf("conditional write rejected after granting its unselected branch: %v", err)
	}
	server.rolePrivileges["conditional_writer"] = append(server.rolePrivileges["conditional_writer"],
		Privilege{Effect: "DENY", Scope: "GRAPH", Action: "CREATE", Graph: "gql", EntityKind: "NODE", Elements: []string{"Other"}},
	)
	if err := server.authorizeQuery(requester, queryText); err != nil {
		t.Fatalf("DENY on an unselected conditional branch blocked the selected branch: %v", err)
	}
}

func TestSameQueryPostWriteReadRequirementsRequireEarlierWriteToSameVariable(t *testing.T) {
	tests := []struct {
		name      string
		query     string
		property  string
		wantGrant bool
	}{
		{name: "SET then RETURN same property", query: `MATCH (n:Person) SET n.email = 'new' RETURN n.email`, property: "email", wantGrant: true},
		{name: "CREATE then RETURN created property", query: `CREATE (n:Person {email: 'new'}) RETURN n.email`, property: "email", wantGrant: true},
		{name: "read-only RETURN", query: `MATCH (n:Person) RETURN n.email`, property: "email"},
		{name: "MERGE reads key before create/update", query: `MERGE (n:Person {email: 'new'}) RETURN n.email`, property: "email"},
		{name: "SET different property", query: `MATCH (n:Person) SET n.name = 'new' RETURN n.email`, property: "email"},
		{name: "SET a different variable", query: `MATCH (n:Person), (m:Person) SET n.email = 'new' RETURN m.email`, property: "email"},
		{name: "binary projection expression", query: `MATCH (n:Person) SET n.email = 'new' RETURN n.email + '!'`, property: "email", wantGrant: true},
		{name: "function projection expression", query: `MATCH (n:Person) SET n.email = 'new' RETURN toString(n.email)`, property: "email", wantGrant: true},
		{name: "list and map expressions", query: `MATCH (n:Person) SET n.email = 'new' RETURN [n.email], {value: n.email}`, property: "email", wantGrant: true},
		{name: "map projection", query: `MATCH (n:Person) SET n.email = 'new' RETURN n{.email}, n.email`, property: "email", wantGrant: true},
		{name: "list comprehension", query: `MATCH (n:Person) SET n.email = 'new' RETURN [x IN [n.email] WHERE x IS NOT NULL | x]`, property: "email", wantGrant: true},
		{name: "map comprehension", query: `MATCH (n:Person) SET n.email = 'new' RETURN {x IN [n.email] | x: x}`, property: "email", wantGrant: true},
		{name: "case expression", query: `MATCH (n:Person) SET n.email = 'new' RETURN CASE WHEN n.email IS NOT NULL THEN n.email ELSE '' END`, property: "email", wantGrant: true},
		{name: "predicate call", query: `MATCH (n:Person) SET n.email = 'new' RETURN all(x IN [n.email] WHERE x IS NOT NULL)`, property: "email", wantGrant: true},
		{name: "index and slice expressions", query: `MATCH (n:Person) SET n.email = 'new' RETURN n.email[0], n.email[0..1]`, property: "email", wantGrant: true},
		{name: "projection order and pagination", query: `MATCH (n:Person) SET n.email = 'new' RETURN n.email ORDER BY n.email SKIP 0 LIMIT 1`, property: "email", wantGrant: true},
		{name: "WITH carries the written entity alias", query: `MATCH (n:Person) SET n.email = 'new' WITH n AS person RETURN person.email`, property: "email", wantGrant: true},
		{name: "WITH star carries the written entity", query: `MATCH (n:Person) SET n.email = 'new' WITH * RETURN n.email`, property: "email", wantGrant: true},
		{name: "post-write WHERE predicate", query: `MATCH (n:Person) SET n.email = 'new' WITH n WHERE n.email IS NOT NULL RETURN n.email`, property: "email", wantGrant: true},
		{name: "UNWIND reads the written property", query: `MATCH (n:Person) SET n.email = 'new' UNWIND [n.email] AS email RETURN email`, property: "email", wantGrant: true},
		{name: "SET map merge then return", query: `MATCH (n:Person) SET n += {email: 'new'} RETURN n.email`, property: "email", wantGrant: true},
		{name: "SET all properties then return", query: `MATCH (n:Person) SET n = {email: 'new'} RETURN n.email`, property: "email", wantGrant: true},
		{name: "CREATE relationship property then return", query: `CREATE (a:Person)-[r:KNOWS {email: 'new'}]->(b:Person) RETURN r.email`, property: "email", wantGrant: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			query, err := cypher.Parse(test.query)
			if err != nil {
				t.Fatalf("parse query: %v", err)
			}
			got := sameQueryPostWriteReadRequirements(query, test.query, nil)
			found := false
			for requirement := range got {
				if requirement.Action == "READ" && requirement.Property == test.property {
					found = true
				}
			}
			if found != test.wantGrant {
				t.Fatalf("post-write READ exemption present=%t, want %t (requirements=%#v)", found, test.wantGrant, got)
			}
		})
	}
}

func TestExpressionSubqueryAuthorizationRequiresTraversal(t *testing.T) {
	queryText := `CYPHER 25 RETURN EXISTS { MATCH (:Secret) } AS found`
	parsed, err := cypher.Parse(queryText)
	if err != nil {
		t.Fatalf("parse EXISTS subquery: %v", err)
	}
	want := privilegeRequirement{Scope: "GRAPH", Action: "TRAVERSE", EntityKind: "NODE", Element: "Secret"}
	if !slices.Contains(queryPrivilegeRequirements(parsed, queryText, nil), want) {
		t.Fatalf("EXISTS subquery omitted traversal requirement %#v", want)
	}
	server := &Server{
		users: map[string]User{"alice": {Roles: []string{"existence_reader"}}},
		rolePrivileges: map[string][]Privilege{"existence_reader": {
			{Effect: "GRANT", Scope: "DATABASE", Action: "ACCESS", Graph: "gql"},
		}},
	}
	requester := &connState{principal: "alice", roles: []string{"existence_reader"}, database: "gql"}
	if err := server.authorizeQuery(requester, queryText); err == nil {
		t.Fatal("EXISTS subquery inspected an ungranted node label")
	}
	server.rolePrivileges["existence_reader"] = append(server.rolePrivileges["existence_reader"],
		Privilege{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "gql", EntityKind: "NODE", Elements: []string{"Secret"}},
	)
	if err := server.authorizeQuery(requester, queryText); err != nil {
		t.Fatalf("EXISTS subquery rejected after TRAVERSE grant: %v", err)
	}
	for _, source := range []string{
		`CYPHER 25 RETURN COUNT { MATCH (:Secret) RETURN 1 } AS matches`,
		`CYPHER 25 RETURN COLLECT { MATCH (:Secret) RETURN 1 } AS values`,
	} {
		query, err := cypher.Parse(source)
		if err != nil {
			t.Fatalf("parse expression subquery %q: %v", source, err)
		}
		if !slices.Contains(queryPrivilegeRequirements(query, source, nil), want) {
			t.Errorf("expression subquery %q omitted traversal requirement %#v", source, want)
		}
	}
}

func TestPatternExpressionBindingsApplyPropertyMasksToFollowingMatch(t *testing.T) {
	queryText := `CYPHER 25 WITH [(y:Secret WHERE y.private = 'probe') | y] AS ys MATCH (y:Public) RETURN y.private`
	parsed, err := cypher.Parse(queryText)
	if err != nil {
		t.Fatalf("parse scoped pattern expression query: %v", err)
	}
	requirements := queryPrivilegeRequirements(parsed, queryText, nil)
	for _, label := range []string{"Secret", "Public"} {
		want := privilegeRequirement{Scope: "GRAPH", Action: "READ", EntityKind: "NODE", Element: label, Property: "private"}
		if !slices.Contains(requirements, want) {
			t.Errorf("variable y's %s scope omitted property READ requirement %#v: %#v", label, want, requirements)
		}
	}
	server := &Server{
		users: map[string]User{"alice": {Roles: []string{"scope_reader"}}},
		rolePrivileges: map[string][]Privilege{"scope_reader": {
			{Effect: "GRANT", Scope: "DATABASE", Action: "ACCESS", Graph: "gql"},
			{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "gql", EntityKind: "NODE", Elements: []string{"Secret", "Public"}},
			{Effect: "GRANT", Scope: "GRAPH", Action: "READ", Graph: "gql", EntityKind: "NODE", Elements: []string{"Public"}, Properties: []string{"private"}},
		}},
	}
	requester := &connState{principal: "alice", roles: []string{"scope_reader"}, database: "gql"}
	if err := server.authorizeQuery(requester, queryText); err != nil {
		t.Fatalf("scoped traversal should let the evaluator mask the unreadable Secret property: %v", err)
	}
	server.rolePrivileges["scope_reader"] = append(server.rolePrivileges["scope_reader"],
		Privilege{Effect: "GRANT", Scope: "GRAPH", Action: "READ", Graph: "gql", EntityKind: "NODE", Elements: []string{"Secret"}, Properties: []string{"private"}},
	)
	if err := server.authorizeQuery(requester, queryText); err != nil {
		t.Fatalf("pattern comprehension rejected after both scoped READ grants: %v", err)
	}
}

func TestPatternExpressionBindingScopeAuthorizationOverBolt(t *testing.T) {
	store, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Query(`CREATE (:Secret {private: 'classified'}), (:Public {private: 'visible'})`); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	server := NewServerWithUsers(store, "gql", map[string]User{
		"alice": {Password: "alice-secret", Roles: []string{"scope_reader"}},
	})
	server.rolePrivileges["scope_reader"] = []Privilege{
		{Effect: "GRANT", Scope: "DATABASE", Action: "ACCESS", Graph: "gql"},
		{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "gql", EntityKind: "NODE", Elements: []string{"Secret", "Public"}},
		{Effect: "GRANT", Scope: "GRAPH", Action: "READ", Graph: "gql", EntityKind: "NODE", Elements: []string{"Public"}, Properties: []string{"private"}},
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	go server.Serve(listener)
	t.Cleanup(func() {
		_ = listener.Close()
		_ = store.Close()
	})
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("alice", "alice-secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	query := `CYPHER 25 WITH [(y:Secret WHERE y.private = 'probe') | y] AS ys MATCH (y:Public) RETURN y.private`
	result, runErr := session.Run(query, nil)
	if runErr != nil {
		t.Fatalf("Bolt RUN rejected query whose inaccessible pattern property is masked: %v", runErr)
	}
	records, err := result.Collect()
	if err != nil || len(records) != 1 || records[0].Values[0] != "visible" {
		t.Fatalf("Bolt query rows=%#v err=%v with scoped traversal and property masking", records, err)
	}
}

func TestExtendedSimpleCaseComparatorMasksUnreadableProperty(t *testing.T) {
	queryText := `CYPHER 25 MATCH (n:Person) RETURN CASE n.age WHEN < n.secret THEN "young" ELSE "old" END`
	query, err := cypher.Parse(queryText)
	if err != nil {
		t.Fatalf("parse extended CASE comparator authorization query: %v", err)
	}
	wantSecretRead := privilegeRequirement{Scope: "GRAPH", Action: "READ", EntityKind: "NODE", Element: "Person", Property: "secret"}
	if got := queryPrivilegeRequirements(query, queryText, nil); !slices.Contains(got, wantSecretRead) {
		t.Fatalf("CASE comparator omitted property READ requirement %#v: %#v", wantSecretRead, got)
	}
	server := &Server{
		users: map[string]User{"alice": {Roles: []string{"case_reader"}}},
		rolePrivileges: map[string][]Privilege{"case_reader": {
			{Effect: "GRANT", Scope: "DATABASE", Action: "ACCESS", Graph: "gql"},
			{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "gql", EntityKind: "NODE", Elements: []string{"Person"}},
			{Effect: "GRANT", Scope: "GRAPH", Action: "READ", Graph: "gql", EntityKind: "NODE", Elements: []string{"Person"}, Properties: []string{"age"}},
		}},
	}
	requester := &connState{principal: "alice", roles: []string{"case_reader"}, database: "gql"}
	if err := server.authorizeQuery(requester, queryText); err != nil {
		t.Fatalf("CASE comparator should evaluate with n.secret masked: %v", err)
	}
	server.rolePrivileges["case_reader"] = append(server.rolePrivileges["case_reader"],
		Privilege{Effect: "GRANT", Scope: "GRAPH", Action: "READ", Graph: "gql", EntityKind: "NODE", Elements: []string{"Person"}, Properties: []string{"secret"}},
	)
	if err := server.authorizeQuery(requester, queryText); err != nil {
		t.Fatalf("CASE comparator read remained denied after granting n.secret: %v", err)
	}
}

func TestExtendedSimpleCaseComparatorPropertyReadAuthorizationOverBolt(t *testing.T) {
	store, err := db.OpenSingleFile(t.TempDir() + "/case-comparator-auth.gqlite")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Query(`CREATE (:Person {age: 20, secret: 25})`); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	server := NewServerWithUsers(store, "gql", map[string]User{
		"alice": {Password: "alice-secret", Roles: []string{"case_reader"}},
	})
	server.rolePrivileges["case_reader"] = []Privilege{
		{Effect: "GRANT", Scope: "DATABASE", Action: "ACCESS", Graph: "gql"},
		{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "gql", EntityKind: "NODE", Elements: []string{"Person"}},
		{Effect: "GRANT", Scope: "GRAPH", Action: "READ", Graph: "gql", EntityKind: "NODE", Elements: []string{"Person"}, Properties: []string{"age"}},
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	go server.Serve(listener)
	t.Cleanup(func() {
		_ = listener.Close()
		_ = store.Close()
	})
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("alice", "alice-secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	query := `CYPHER 25 MATCH (n:Person) RETURN CASE n.age WHEN < n.secret THEN "young" ELSE "old" END`
	result, runErr := session.Run(query, nil)
	if runErr != nil {
		t.Fatalf("Bolt RUN rejected CASE comparator with masked secret property: %v", runErr)
	}
	records, err := result.Collect()
	if err != nil || len(records) != 1 || !reflect.DeepEqual(records[0].Values, []any{"old"}) {
		t.Fatalf("single-file CASE comparator with masked secret = %#v, err=%v", records, err)
	}
}

func TestPrivilegeRequirementsFilterUngrantableGroupedUnionBranches(t *testing.T) {
	queryText := `CYPHER 25 { MATCH (p:Public) RETURN p UNION ALL { MATCH (s:Secret) RETURN s UNION ALL MATCH (d:DeepSecret) RETURN d } } UNION ALL MATCH (o:Other) RETURN o`
	query, err := cypher.Parse(queryText)
	if err != nil {
		t.Fatalf("parse grouped UNION authorization query: %v", err)
	}
	requirements := queryPrivilegeRequirements(query, queryText, nil)
	for _, label := range []string{"Public", "Secret", "DeepSecret", "Other"} {
		want := privilegeRequirement{Scope: "GRAPH", Action: "TRAVERSE", EntityKind: "NODE", Element: label}
		found := false
		for _, requirement := range requirements {
			if requirement == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("grouped UNION authorization omitted %s: %#v", label, requirements)
		}
	}

	server := &Server{
		users: map[string]User{"alice": {Roles: []string{"limited_reader"}}},
		rolePrivileges: map[string][]Privilege{"limited_reader": {
			{Effect: "GRANT", Scope: "DATABASE", Action: "ACCESS", Graph: "gql"},
			{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "gql", EntityKind: "NODE", Elements: []string{"Public"}},
			{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "gql", EntityKind: "NODE", Elements: []string{"Other"}},
		}},
	}
	requester := &connState{principal: "alice", roles: []string{"limited_reader"}, database: "gql"}
	if err := server.authorizeQuery(requester, queryText); err != nil {
		t.Fatalf("scoped traversals should let row filters suppress ungranted UNION branches: %v", err)
	}
	var missing []string
	for _, requirement := range requirements {
		granted, denied := server.rolePrivilegeFlagsForUser([]string{"limited_reader"}, "alice", "gql", requirement)
		if denied || !granted {
			missing = append(missing, requirement.Element)
		}
	}
	if !reflect.DeepEqual(missing, []string{"Secret", "DeepSecret"}) {
		t.Fatalf("missing grouped-branch privileges = %#v, want both nested labels; requirements=%#v", missing, requirements)
	}
	server.rolePrivileges["limited_reader"] = append(server.rolePrivileges["limited_reader"],
		Privilege{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "gql", EntityKind: "NODE", Elements: []string{"Secret", "DeepSecret"}})
	if err := server.authorizeQuery(requester, queryText); err != nil {
		t.Fatalf("grouped UNION rejected after every branch was granted: %v", err)
	}
}

func TestNextAfterUnionPreservesPropertyReadPrivilegesForEntityAliases(t *testing.T) {
	queryText := `CYPHER 25 MATCH (p:Public) RETURN p AS entity UNION ALL MATCH (s:Secret) RETURN s AS entity NEXT RETURN entity.private`
	query, err := cypher.Parse(queryText)
	if err != nil {
		t.Fatalf("parse NEXT after UNION authorization query: %v", err)
	}
	requirements := queryPrivilegeRequirements(query, queryText, nil)
	for _, label := range []string{"Public", "Secret"} {
		want := privilegeRequirement{Scope: "GRAPH", Action: "READ", EntityKind: "NODE", Element: label, Property: "private"}
		found := false
		for _, requirement := range requirements {
			if requirement == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("NEXT after UNION omitted %s property READ: %#v", label, requirements)
		}
	}

	server := &Server{
		users: map[string]User{"alice": {Roles: []string{"entity_reader"}}},
		rolePrivileges: map[string][]Privilege{"entity_reader": {
			{Effect: "GRANT", Scope: "DATABASE", Action: "ACCESS", Graph: "gql"},
			{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "gql", EntityKind: "NODE", Elements: []string{"Public", "Secret"}},
		}},
	}
	requester := &connState{principal: "alice", roles: []string{"entity_reader"}, database: "gql"}
	if err := server.authorizeQuery(requester, queryText); err != nil {
		t.Fatalf("NEXT after UNION should defer scoped reads to property masking: %v", err)
	}
	server.rolePrivileges["entity_reader"] = append(server.rolePrivileges["entity_reader"],
		Privilege{Effect: "GRANT", Scope: "GRAPH", Action: "READ", Graph: "gql", EntityKind: "NODE", Elements: []string{"Public", "Secret"}, Properties: []string{"private"}})
	server.rolePrivileges["entity_reader"] = append(server.rolePrivileges["entity_reader"],
		Privilege{Effect: "DENY", Scope: "GRAPH", Action: "READ", Graph: "gql", EntityKind: "NODE", Elements: []string{"Secret"}, Properties: []string{"private"}})
	if err := server.authorizeQuery(requester, queryText); err != nil {
		t.Fatalf("DENY READ on one UNION branch should mask that property, not reject the query: %v", err)
	}
	server.rolePrivileges["entity_reader"] = server.rolePrivileges["entity_reader"][:len(server.rolePrivileges["entity_reader"])-1]
	if err := server.authorizeQuery(requester, queryText); err != nil {
		t.Fatalf("property READ grants for both UNION entity types were rejected: %v", err)
	}
}

func TestNextAfterUnionRequiresWritePrivilegesForEveryEntityAliasType(t *testing.T) {
	queryText := `CYPHER 25 MATCH (p:Public) RETURN p AS entity UNION ALL MATCH (s:Secret) RETURN s AS entity NEXT SET entity.private = 'updated' RETURN entity`
	query, err := cypher.Parse(queryText)
	if err != nil {
		t.Fatalf("parse NEXT after UNION property write: %v", err)
	}
	requirements := queryPrivilegeRequirements(query, queryText, nil)
	for _, requirement := range requirements {
		if requirement.Action == "READ" && requirement.Property == "private" {
			t.Errorf("SET target was incorrectly treated as a property read: %#v", requirement)
		}
	}
	for _, label := range []string{"Public", "Secret"} {
		want := privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: label, Property: "private"}
		found := false
		for _, requirement := range requirements {
			if requirement == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("NEXT after UNION omitted %s property write privilege: %#v", label, requirements)
		}
	}
	server := &Server{
		users: map[string]User{"alice": {Roles: []string{"entity_writer"}}},
		rolePrivileges: map[string][]Privilege{"entity_writer": {
			{Effect: "GRANT", Scope: "DATABASE", Action: "ACCESS", Graph: "gql"},
			{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "gql", EntityKind: "NODE", Elements: []string{"Public", "Secret"}},
		}},
	}
	requester := &connState{principal: "alice", roles: []string{"entity_writer"}, database: "gql"}
	if err := server.authorizeQuery(requester, queryText); err == nil {
		t.Fatal("UNION NEXT property write bypassed SET PROPERTY requirements")
	}
	server.rolePrivileges["entity_writer"] = append(server.rolePrivileges["entity_writer"], Privilege{
		Effect: "GRANT", Scope: "GRAPH", Action: "SET PROPERTY", Graph: "gql", EntityKind: "NODE",
		Elements: []string{"Public", "Secret"}, Properties: []string{"private"},
	})
	if err := server.authorizeQuery(requester, queryText); err != nil {
		t.Fatalf("UNION NEXT write was rejected despite type-specific grants for both branches: %v; requirements=%#v", err, requirements)
	}
	server.rolePrivileges["entity_writer"] = server.rolePrivileges["entity_writer"][:2]
	for _, requirement := range requirements {
		if requirement.Action != "SET PROPERTY" {
			continue
		}
		granted, denied := server.rolePrivilegeFlagsForUser([]string{"entity_writer"}, "alice", "gql", requirement)
		if granted || denied {
			t.Fatalf("TRAVERSE-only role unexpectedly satisfied %s on %s.%s", requirement.Action, requirement.Element, requirement.Property)
		}
	}
	server.rolePrivileges["entity_writer"] = append(server.rolePrivileges["entity_writer"], Privilege{
		Effect: "GRANT", Scope: "GRAPH", Action: "SET PROPERTY", Graph: "gql", EntityKind: "NODE",
		Elements: []string{"Public", "Secret"}, Properties: []string{"private"},
	})
	for _, requirement := range requirements {
		if requirement.Action != "SET PROPERTY" {
			continue
		}
		granted, denied := server.rolePrivilegeFlagsForUser([]string{"entity_writer"}, "alice", "gql", requirement)
		if !granted || denied {
			t.Fatalf("specific grant did not satisfy %s on %s.%s; requirements=%#v", requirement.Action, requirement.Element, requirement.Property, requirements)
		}
	}
}

func TestGraphPrivilegePatternSelectorsRejectWriteActions(t *testing.T) {
	server := &Server{
		users:          map[string]User{"root": {Roles: []string{"admin"}}},
		rolePrivileges: map[string][]Privilege{"reader": {}},
	}
	admin := &connState{principal: "root", roles: []string{"admin"}}
	for _, query := range []string{
		"GRANT CREATE ON GRAPH gql FOR (n:Person) TO reader",
		"DENY DELETE ON GRAPH gql FOR (n:Person) TO reader",
		"GRANT MERGE ON GRAPH gql FOR (n:Person) TO reader",
		"GRANT SET LABEL Person ON GRAPH gql FOR (n:Person) TO reader",
		"GRANT SET PROPERTY {name} ON GRAPH gql FOR (n:Person) TO reader",
		"GRANT REMOVE LABEL Person ON GRAPH gql FOR (n:Person) TO reader",
		"GRANT REMOVE PROPERTY {name} ON GRAPH gql FOR (n:Person) TO reader",
		"GRANT WRITE ON GRAPH gql FOR (n:Person) TO reader",
		"GRANT CREATE ON GRAPH gql FOR ()-[r:KNOWS]->() TO reader",
		"GRANT DELETE ON GRAPH gql FOR ()-[r:KNOWS]-() TO reader",
		"GRANT WRITE ON GRAPH gql NODES Person TO reader",
		"GRANT ALL GRAPH PRIVILEGES ON GRAPH gql ELEMENTS * TO reader",
		"GRANT TRAVERSE {name} ON GRAPH gql TO reader",
		"GRANT CREATE {name} ON GRAPH gql TO reader",
	} {
		if _, handled, err := server.executeAdminQueryWithParams(admin, query, nil); err == nil || !handled {
			t.Errorf("write privilege accepted an unsupported FOR pattern selector %q: handled=%v err=%v", query, handled, err)
		}
		if got := server.rolePrivileges["reader"]; len(got) != 0 {
			t.Errorf("rejected selector %q mutated the privilege catalog: got %#v", query, got)
		}
	}

	for _, query := range []string{
		"GRANT MATCH ON GRAPH gql FOR (n:Person) TO reader",
		"GRANT TRAVERSE ON GRAPH gql FOR ()-[r:KNOWS]->() TO reader",
		"GRANT CREATE ON GRAPH gql NODES Person TO reader",
		"GRANT READ {name} ON GRAPH gql NODES Person TO reader",
		"GRANT SET LABEL Person ON GRAPH gql TO reader",
		"GRANT REMOVE LABEL Private ON GRAPH gql TO reader",
	} {
		if _, handled, err := server.executeAdminQueryWithParams(admin, query, nil); err != nil || !handled {
			t.Errorf("read privilege rejected a valid FOR pattern selector %q: handled=%v err=%v", query, handled, err)
		}
	}
	for _, required := range []privilegeRequirement{
		{Scope: "GRAPH", Action: "SET LABEL", EntityKind: "NODE", Element: "Person"},
		{Scope: "GRAPH", Action: "REMOVE LABEL", EntityKind: "NODE", Element: "Private"},
	} {
		if granted, denied := server.rolePrivilegeFlagsForUser([]string{"reader"}, "alice", "gql", required); !granted || denied {
			t.Errorf("canonical label privilege did not enforce for %#v: granted=%v denied=%v", required, granted, denied)
		}
	}
	shown, handled, err := server.executeAdminQueryWithParams(admin, "SHOW ROLE reader PRIVILEGES AS COMMANDS", nil)
	if err != nil || !handled {
		t.Fatalf("show canonical label privilege commands: handled=%v err=%v", handled, err)
	}
	for _, want := range []string{"GRANT SET LABEL Person ON GRAPH gql TO reader", "GRANT REMOVE LABEL Private ON GRAPH gql TO reader"} {
		found := false
		for _, row := range shown.Rows {
			found = found || len(row) > 0 && row[0] == want
		}
		if !found {
			t.Errorf("SHOW PRIVILEGES omitted canonical label command %q: %#v", want, shown.Rows)
		}
	}
}

func TestServerTopologyProceduresRequireServerManagement(t *testing.T) {
	server := &Server{}
	user := &connState{principal: "alice", roles: []string{"operator"}}
	for _, source := range []string{
		`CALL dbms.cluster.cordonServer('worker')`,
		`CALL dbms.cluster.uncordonServer('worker')`,
		`CALL dbms.cluster.setAutomaticallyEnableFreeServers(true)`,
		`CALL dbms.cluster.reallocateNumberOfDatabases(1, true)`,
		`CALL dbms.cluster.reallocateDatabase('analytics', true)`,
		`CALL dbms.cluster.deallocateNumberOfDatabases('worker', 1, true)`,
		`CALL dbms.cluster.deallocateDatabaseFromServer('worker', 'analytics', true)`,
		`CALL dbms.cluster.deallocateDatabaseFromServers(['worker', 'worker-2'], 'analytics', true)`,
	} {
		query, err := cypher.Parse(source)
		if err != nil {
			t.Fatal(err)
		}
		if err := server.authorizeProcedureCalls(user, query); err == nil {
			t.Fatalf("%s accepted a role without SERVER MANAGEMENT", source)
		}
		server.rolePrivileges = map[string][]Privilege{"operator": {{Effect: "GRANT", Scope: "DBMS", Action: "SERVER MANAGEMENT"}}}
		if err := server.authorizeProcedureCalls(user, query); err != nil {
			t.Fatalf("SERVER MANAGEMENT grant did not authorize %s: %v", source, err)
		}
		server.rolePrivileges["operator"] = append(server.rolePrivileges["operator"], Privilege{Effect: "DENY", Scope: "DBMS", Action: "SERVER MANAGEMENT"})
		if err := server.authorizeProcedureCalls(user, query); err == nil {
			t.Fatalf("DENY SERVER MANAGEMENT did not override the grant for %s", source)
		}
	}
}

func TestDryRunTopologyCommandsRequireAllocationPrivileges(t *testing.T) {
	queries := []struct {
		source string
		action string
	}{
		{`DRYRUN REALLOCATE DATABASES`, "REALLOCATE DATABASE"},
		{`DRYRUN DEALLOCATE DATABASES FROM SERVERS 'worker'`, "DEALLOCATE DATABASE"},
	}
	for _, test := range queries {
		t.Run(test.source, func(t *testing.T) {
			requirement, ok := adminPrivilegeRequirement(test.source)
			if !ok || requirement.Scope != "DBMS" || requirement.Action != test.action {
				t.Fatalf("admin privilege requirement = %#v, %v; want DBMS %s", requirement, ok, test.action)
			}
			server := &Server{
				users:          map[string]User{"alice": {Roles: []string{"operator"}}},
				rolePrivileges: map[string][]Privilege{},
			}
			requester := &connState{principal: "alice", roles: []string{"operator"}}
			if err := server.authorizeQuery(requester, test.source); err == nil {
				t.Fatal("dry-run topology command bypassed DBMS authorization")
			}
			server.rolePrivileges["operator"] = []Privilege{{Effect: "GRANT", Scope: "DBMS", Action: test.action}}
			if err := server.authorizeQuery(requester, test.source); err != nil {
				t.Fatalf("matching allocation grant rejected dry-run command: %v", err)
			}
			server.rolePrivileges["operator"] = append(server.rolePrivileges["operator"], Privilege{Effect: "DENY", Scope: "DBMS", Action: test.action})
			if err := server.authorizeQuery(requester, test.source); err == nil {
				t.Fatal("DENY did not override the allocation grant for dry-run command")
			}
		})
	}
}

func TestShowServersUsesNeo4jPluralPrivilegeWithLegacyAlias(t *testing.T) {
	requirement, ok := adminPrivilegeRequirement(`SHOW SERVERS`)
	if !ok || requirement.Scope != "DBMS" || requirement.Action != "SHOW SERVERS" {
		t.Fatalf("SHOW SERVERS privilege requirement = %#v, %v", requirement, ok)
	}
	for _, action := range []string{"SHOW SERVERS", "SHOW SERVER", "SERVER MANAGEMENT"} {
		server := &Server{rolePrivileges: map[string][]Privilege{"operator": {{Effect: "GRANT", Scope: "DBMS", Action: action}}}}
		granted, denied := server.rolePrivilegeFlagsFor([]string{"operator"}, "", requirement)
		if !granted || denied {
			t.Errorf("grant %q does not authorize SHOW SERVERS: granted=%v denied=%v", action, granted, denied)
		}
	}
	server := &Server{rolePrivileges: map[string][]Privilege{"operator": {
		{Effect: "GRANT", Scope: "DBMS", Action: "SHOW SERVERS"},
		{Effect: "DENY", Scope: "DBMS", Action: "SHOW SERVERS"},
	}}}
	granted, denied := server.rolePrivilegeFlagsFor([]string{"operator"}, "", requirement)
	if !granted || !denied {
		t.Fatalf("DENY SHOW SERVERS flags = granted:%v denied:%v", granted, denied)
	}
}

func TestSupportedPrivilegeCatalogActionsHaveEnforceableScopes(t *testing.T) {
	result := showSupportedPrivileges()
	if result == nil || len(result.Rows) == 0 {
		t.Fatal("supported privilege catalog is empty")
	}
	targetScopes := map[string]string{
		"graph":    "GRAPH",
		"database": "DATABASE",
		"dbms":     "DBMS",
		"all data": "FILE",
		"cidr":     "FILE",
	}
	for _, row := range result.Rows {
		if len(row) < 3 {
			t.Fatalf("malformed supported privilege row: %#v", row)
		}
		action, _ := row[0].(string)
		qualifier, _ := row[1].(string)
		target, _ := row[2].(string)
		scope, ok := targetScopes[target]
		if !ok {
			t.Errorf("supported privilege %q has unknown target %q", action, target)
			continue
		}
		grantAction := action
		if qualifier == "function" || qualifier == "procedure" {
			grantAction += " *"
		}
		normalized := normalizePrivilegeAction(grantAction)
		if normalized == "" || !privilegeActionAllowedAtScope(normalized, scope) {
			t.Errorf("catalog advertises %q for %s, but equivalent grant %q is not accepted at scope %s", action, target, grantAction, scope)
			continue
		}
		requirement := privilegeRequirement{Scope: scope, Action: normalized, Element: "probe", Property: "probe"}
		properties := []string(nil)
		if qualifier == "secret" {
			properties = []string{"*"}
		}
		server := &Server{rolePrivileges: map[string][]Privilege{
			"probe": {{Effect: "GRANT", Scope: scope, Graph: "*", Action: normalized, Properties: properties}},
		}}
		granted, denied := server.rolePrivilegeFlagsFor([]string{"probe"}, "probe-graph", requirement)
		if !granted || denied {
			t.Errorf("catalog action %q did not authorize its %s resource pair: granted=%v denied=%v", grantAction, scope, granted, denied)
			continue
		}
		server.rolePrivileges["probe"] = append(server.rolePrivileges["probe"], Privilege{
			Effect: "DENY", Scope: scope, Graph: "*", Action: normalized, Properties: properties,
		})
		granted, denied = server.rolePrivilegeFlagsFor([]string{"probe"}, "probe-graph", requirement)
		if !granted || !denied {
			t.Errorf("catalog action %q did not preserve deny-over-grant at %s: granted=%v denied=%v", grantAction, scope, granted, denied)
		}
	}
}

func TestSupportedPrivilegeCatalogDescriptionsAreActionSpecific(t *testing.T) {
	result := showSupportedPrivileges()
	for _, row := range result.Rows {
		if len(row) < 3 {
			t.Fatalf("malformed supported privilege row: %#v", row)
		}
		action, _ := row[0].(string)
		qualifier, _ := row[1].(string)
		target, _ := row[2].(string)
		description := supportedPrivilegeDescription(supportedPrivilege{
			action: action, qualifier: qualifier, target: target,
		})
		if description == "" || description == "Allows "+action+" operations." {
			t.Errorf("supported privilege %q (%s) has only a generic description %q", action, target, description)
		}
	}
}

func TestDescribeSupportedPrivilegeCoversExecutionAndFallbackDescriptions(t *testing.T) {
	tests := []struct {
		name, action, qualifier, want string
	}{
		{"procedure", "execute", "procedure", "Allows executing matching procedures."},
		{"boosted procedure spelling", "execute boosted", "procedure", "Allows executing matching procedures with elevated privileges."},
		{"boosted procedure qualifier", "execute", "boosted procedure", "Allows executing matching procedures with elevated privileges."},
		{"function", "execute", "function", "Allows executing matching user-defined functions."},
		{"boosted function spelling", "execute boosted", "function", "Allows executing matching user-defined functions with elevated privileges."},
		{"boosted function qualifier", "execute", "boosted function", "Allows executing matching user-defined functions with elevated privileges."},
		{"known action", "traverse", "", "Allows traversing matching nodes and relationships."},
		{"normalized action", "show transactions", "", "Allows listing transactions for the selected users in the selected database."},
		{"generic extension fallback", "custom action", "", "Allows custom action operations."},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := describeSupportedPrivilege(test.action, test.qualifier); got != test.want {
				t.Fatalf("describeSupportedPrivilege(%q, %q) = %q, want %q", test.action, test.qualifier, got, test.want)
			}
		})
	}
}

func TestAdministrativePrivilegeRequirementsEnforceCommandScopes(t *testing.T) {
	tests := []struct {
		query  string
		scope  string
		action string
	}{
		{"CREATE ROLE analyst", "DBMS", "CREATE ROLE"},
		{"DROP ROLE analyst", "DBMS", "DROP ROLE"},
		{"RENAME ROLE analyst TO reader", "DBMS", "RENAME ROLE"},
		{"SHOW ROLES", "DBMS", "SHOW ROLE"},
		{"CREATE USER analyst SET PASSWORD 'secret'", "DBMS", "CREATE USER"},
		{"ALTER USER analyst SET PASSWORD 'secret'", "DBMS", "SET PASSWORDS"},
		{"ALTER USER analyst REMOVE AUTH 'oidc' SET AUTH 'native' { SET PASSWORD 'secret' }", "DBMS", "SET AUTH"},
		{"ALTER USER analyst SET UNKNOWN OPTION", "DBMS", "ALTER USER"},
		{"DROP USER analyst", "DBMS", "DROP USER"},
		{"RENAME USER analyst TO analyst2", "DBMS", "RENAME USER"},
		{"GRANT ROLE reader TO analyst", "DBMS", "ASSIGN ROLE"},
		{"REVOKE ROLE reader FROM analyst", "DBMS", "REMOVE ROLE"},
		{"SHOW USERS", "DBMS", "SHOW USER"},
		{"SHOW DATABASES", "DBMS", "SHOW DATABASE"},
		{"CREATE DATABASE analytics", "DBMS", "CREATE DATABASE"},
		{"CREATE COMPOSITE DATABASE regional", "DBMS", "CREATE COMPOSITE DATABASE"},
		{"DROP DATABASE analytics", "DBMS", "DROP DATABASE"},
		{"DROP COMPOSITE DATABASE regional", "DBMS", "DROP COMPOSITE DATABASE"},
		{"START DATABASE analytics", "DATABASE", "START"},
		{"STOP DATABASE analytics", "DATABASE", "STOP"},
		{"ALTER DATABASE analytics SET ACCESS READ ONLY", "DATABASE", "SET DATABASE ACCESS"},
		{"ALTER DATABASE analytics SET DEFAULT LANGUAGE CYPHER 25", "DATABASE", "SET DATABASE DEFAULT LANGUAGE"},
		{"CREATE ALIAS reporting FOR DATABASE analytics", "DBMS", "CREATE ALIAS"},
		{"DROP ALIAS reporting", "DBMS", "DROP ALIAS"},
		{"DROP ALIAS reporting FOR DATABASE", "DBMS", "DROP ALIAS"},
		{"DROP ALIAS reporting IF EXISTS FOR DATABASE", "DBMS", "DROP ALIAS"},
		{"SHOW ALIASES", "DBMS", "SHOW ALIAS"},
		{"SHOW DEFAULT DATABASE", "DBMS", "SHOW DATABASE"},
		{"CREATE AUTH RULE local_rule SET CONDITION true", "DBMS", "CREATE AUTH RULE"},
		{"ALTER AUTH RULE local_rule SET ENABLED false", "DBMS", "ALTER AUTH RULE"},
		{"DROP AUTH RULE local_rule", "DBMS", "DROP AUTH RULE"},
		{"RENAME AUTH RULE local_rule TO local_rule2", "DBMS", "RENAME AUTH RULE"},
		{"SHOW AUTH RULES", "DBMS", "SHOW AUTH RULE"},
		{"GRANT READ ON GRAPH * TO reader", "DBMS", "ASSIGN PRIVILEGE"},
		{"REVOKE GRANT READ ON GRAPH * FROM reader", "DBMS", "REMOVE PRIVILEGE"},
		{"SHOW PRIVILEGES", "DBMS", "SHOW PRIVILEGE"},
		{"CREATE INDEX person_name FOR (n:Person) ON (n.name)", "DATABASE", "CREATE INDEX"},
		{"CREATE INDEX FOR (n:Person) ON (n.name, n.tenant)", "DATABASE", "CREATE INDEX"},
		{"CREATE RANGE INDEX person_age FOR (n:Person) ON (n.age)", "DATABASE", "CREATE INDEX"},
		{"CREATE TEXT INDEX person_text FOR (n:Person) ON (n.name)", "DATABASE", "CREATE INDEX"},
		{"CREATE POINT INDEX place_location FOR (n:Place) ON (n.location)", "DATABASE", "CREATE INDEX"},
		{"CREATE LOOKUP INDEX lookup_node FOR (n) ON EACH labels(n)", "DATABASE", "CREATE INDEX"},
		{"CREATE FULLTEXT INDEX person_search FOR (n:Person) ON EACH [n.name]", "DATABASE", "CREATE INDEX"},
		{"CREATE VECTOR INDEX person_embedding FOR (n:Person) ON (n.embedding)", "DATABASE", "CREATE INDEX"},
		{"SHOW INDEXES", "DATABASE", "SHOW INDEX"},
		{"CREATE CONSTRAINT person_key FOR (n:Person) REQUIRE n.id IS NODE KEY", "DATABASE", "CREATE CONSTRAINT"},
		{"CREATE CONSTRAINT FOR (n:Person) REQUIRE n.id IS NODE KEY", "DATABASE", "CREATE CONSTRAINT"},
		{"CREATE CONSTRAINT owns_key FOR ()-[r:OWNS]-() REQUIRE r.id IS RELATIONSHIP KEY", "DATABASE", "CREATE CONSTRAINT"},
		{"CREATE CONSTRAINT access_key FOR ()-[r:ACCESS]-() REQUIRE (r.user, r.asset) IS RELATIONSHIP KEY", "DATABASE", "CREATE CONSTRAINT"},
		{"CREATE CONSTRAINT owns_score FOR ()-[r:OWNS]-() REQUIRE r.score IS :: INTEGER", "DATABASE", "CREATE CONSTRAINT"},
		{"SHOW CONSTRAINTS", "DATABASE", "SHOW CONSTRAINT"},
		{"ALTER SERVER worker SET OPTIONS {mode: 'maintenance'}", "DBMS", "ALTER SERVER"},
		{"CREATE SERVER worker OPTIONS {address: 'bolt://worker:7687'}", "DBMS", "CREATE SERVER"},
		{"ENABLE SERVER worker", "DBMS", "ENABLE SERVER"},
		{"DROP SERVER worker", "DBMS", "DROP SERVER"},
		{"RENAME SERVER worker TO worker_2", "DBMS", "RENAME SERVER"},
		{"SHOW SERVERS", "DBMS", "SHOW SERVERS"},
		{"REALLOCATE DATABASES", "DBMS", "REALLOCATE DATABASE"},
		{"DEALLOCATE DATABASES FROM SERVERS 'worker'", "DBMS", "DEALLOCATE DATABASE"},
		{"DROP INDEX person_name", "DATABASE", "DROP INDEX"},
		{"DROP RANGE INDEX person_age", "DATABASE", "DROP INDEX"},
		{"DROP TEXT INDEX person_text", "DATABASE", "DROP INDEX"},
		{"DROP POINT INDEX place_location", "DATABASE", "DROP INDEX"},
		{"DROP LOOKUP INDEX lookup_node", "DATABASE", "DROP INDEX"},
		{"DROP FULLTEXT INDEX person_search", "DATABASE", "DROP INDEX"},
		{"DROP VECTOR INDEX person_embedding", "DATABASE", "DROP INDEX"},
		{"DROP CONSTRAINT person_key", "DATABASE", "DROP CONSTRAINT"},
	}

	for _, test := range tests {
		t.Run(test.query, func(t *testing.T) {
			requirement, ok := adminPrivilegeRequirement(test.query)
			if !ok || requirement.Scope != test.scope || requirement.Action != test.action {
				t.Fatalf("admin privilege requirement = %#v, %v; want %s/%s", requirement, ok, test.scope, test.action)
			}
			server := &Server{
				users:          map[string]User{"alice": {Roles: []string{"operator"}}},
				rolePrivileges: map[string][]Privilege{"operator": {}},
			}
			database := "gql"
			if strings.Contains(test.query, "DATABASE analytics") {
				database = "analytics"
			}
			requester := &connState{principal: "alice", roles: []string{"operator"}, database: database}
			if err := server.authorizeQuery(requester, test.query); err == nil {
				t.Fatal("administrative command bypassed its privilege")
			}
			grant := Privilege{Effect: "GRANT", Scope: test.scope, Graph: database, Action: test.action}
			if test.scope == "DATABASE" {
				wrongDatabaseGrant := grant
				wrongDatabaseGrant.Graph = "another_database"
				server.rolePrivileges["operator"] = []Privilege{wrongDatabaseGrant}
				if err := server.authorizeQuery(requester, test.query); err == nil {
					t.Fatal("database-scoped administrative command accepted a grant for another database")
				}
			}
			server.rolePrivileges["operator"] = []Privilege{grant}
			if err := server.authorizeQuery(requester, test.query); err != nil {
				t.Fatalf("matching %s/%s grant rejected: %v", test.scope, test.action, err)
			}
			grant.Effect = "DENY"
			server.rolePrivileges["operator"] = append(server.rolePrivileges["operator"], grant)
			if err := server.authorizeQuery(requester, test.query); err == nil {
				t.Fatal("DENY did not override the matching grant")
			}
		})
	}
}

func TestAdministrativeAuthorizationCannotBeBypassedWithCypherComments(t *testing.T) {
	tests := []struct {
		query  string
		scope  string
		action string
	}{
		{"/* leading */ SHOW DATABASES", "DBMS", "SHOW DATABASE"},
		{"SHOW/* between */ INDEXES", "DATABASE", "SHOW INDEX"},
		{"CYPHER 25 /* prefix */ SHOW DATABASES", "DBMS", "SHOW DATABASE"},
		{"// leading line comment\n CYPHER 25 SHOW INDEXES", "DATABASE", "SHOW INDEX"},
	}
	for _, test := range tests {
		t.Run(test.query, func(t *testing.T) {
			server := &Server{
				users:          map[string]User{"alice": {Roles: []string{"viewer"}}},
				rolePrivileges: map[string][]Privilege{"viewer": {}},
			}
			requester := &connState{principal: "alice", roles: []string{"viewer"}, database: "gql"}
			if err := server.authorizeQuery(requester, test.query); err == nil || !strings.Contains(err.Error(), "administrative query requires privilege") {
				t.Fatalf("comment-prefixed admin command authorization error = %v; want missing %s/%s privilege", err, test.scope, test.action)
			}
			server.rolePrivileges["viewer"] = []Privilege{{Effect: "GRANT", Scope: test.scope, Graph: "gql", Action: test.action}}
			if err := server.authorizeQuery(requester, test.query); err != nil {
				t.Fatalf("matching comment-prefixed %s/%s grant rejected: %v", test.scope, test.action, err)
			}
			server.rolePrivileges["viewer"] = append(server.rolePrivileges["viewer"], Privilege{Effect: "DENY", Scope: test.scope, Graph: "gql", Action: test.action})
			if err := server.authorizeQuery(requester, test.query); err == nil {
				t.Fatal("DENY failed to override the matching comment-prefixed admin grant")
			}
		})
	}
}

func TestAdministrativePrivilegeRequirementAdditionalCommands(t *testing.T) {
	tests := []struct {
		query  string
		scope  string
		action string
	}{
		{"SHOW AUTH RULE alice PRIVILEGES", "DBMS", "SHOW PRIVILEGE"},
		{"ALTER USER alice SET TAGS {team: 'analytics'}", "DBMS", "SET USER METADATA"},
		{"SHOW SUPPORTED PRIVILEGES", "DBMS", "SHOW PRIVILEGE"},
		{"SHOW SETTINGS", "DBMS", "SHOW SETTING"},
		{"SHOW FUNCTIONS EXECUTABLE BY alice", "DBMS", "SHOW USER"},
		{"SHOW PROCEDURES EXECUTABLE BY alice", "DBMS", "SHOW USER"},
		{"SHOW USER alice PRIVILEGES", "DBMS", "SHOW PRIVILEGE"},
		{"SHOW CURRENT USER", "DBMS", "SHOW USER"},
		{"SHOW USERS WITH AUTH AS COMMANDS", "DBMS", "SHOW USER CREDENTIALS"},
		{"ALTER USER alice SET AUTH 'native' { SET PASSWORD 'next-secret' }", "DBMS", "SET AUTH"},
		{"ALTER USER alice REMOVE AUTH 'native'", "DBMS", "SET AUTH"},
		{"ALTER USER alice REMOVE ALL AUTH SET AUTH 'native' { SET PASSWORD 'next-secret' }", "DBMS", "SET AUTH"},
		{"ALTER USER alice SET STATUS SUSPENDED", "DBMS", "SET USER STATUS"},
		{"ALTER USER alice SET HOME DATABASE analytics", "DBMS", "SET USER HOME DATABASE"},
		{"ALTER USER alice SET UNKNOWN OPTION", "DBMS", "ALTER USER"},
		{"SHOW TRANSACTIONS", "DATABASE", "SHOW TRANSACTION"},
		{"TERMINATE TRANSACTION 'tx-id'", "DATABASE", "TERMINATE TRANSACTION"},
		{"SHOW CURRENT GRAPH TYPE", "DATABASE", "SHOW CONSTRAINT"},
		{"ALTER CURRENT GRAPH TYPE SET { (:Person => {name :: STRING NOT NULL}) }", "DATABASE", "CREATE CONSTRAINT"},
		{"CREATE OR REPLACE DATABASE analytics", "DBMS", "CREATE DATABASE"},
		{"CREATE OR REPLACE COMPOSITE DATABASE regional", "DBMS", "CREATE COMPOSITE DATABASE"},
		{"CREATE ALIAS reporting FOR DATABASE analytics AT 'bolt://remote:7687' OIDC CREDENTIAL FORWARDING", "DBMS", "CREATE ALIAS"},
		{"CREATE ALIAS reporting FOR DATABASE analytics AT 'bolt://remote:7687' USER service PASSWORD 'secret'", "DBMS", "CREATE ALIAS"},
		{"ALTER ALIAS reporting SET DATABASE TARGET analytics", "DBMS", "ALTER ALIAS"},
		{"DROP ALIAS reporting", "DBMS", "DROP ALIAS"},
		{"ALTER DATABASE analytics SET TOPOLOGY 1 PRIMARY 0 SECONDARIES", "DATABASE", "ALTER DATABASE"},
		{"ALTER DATABASE analytics SET OPTION txLogEnrichment 'FULL'", "DATABASE", "ALTER DATABASE"},
		{"ALTER DATABASE analytics REMOVE OPTION txLogEnrichment", "DATABASE", "ALTER DATABASE"},
	}
	for _, test := range tests {
		t.Run(test.query, func(t *testing.T) {
			got, ok := adminPrivilegeRequirement(test.query)
			if !ok || got.Scope != test.scope || got.Action != test.action {
				t.Fatalf("admin privilege requirement = %#v, %v; want %s/%s", got, ok, test.scope, test.action)
			}
		})
	}
	if _, ok := adminPrivilegeRequirement("MATCH (n) RETURN n"); ok {
		t.Fatal("ordinary Cypher query was classified as an administrative command")
	}
}

func TestAdministrativePrivilegeAdditionalCommandsEnforceMappedAction(t *testing.T) {
	tests := []struct {
		name         string
		query        string
		extraActions []string
	}{
		{name: "database catalog", query: "SHOW DATABASES"},
		{name: "alias catalog", query: "SHOW ALIASES"},
		{name: "role catalog", query: "SHOW ROLES"},
		{name: "privilege catalog", query: "SHOW PRIVILEGES"},
		{name: "auth rule catalog", query: "SHOW AUTH RULES"},
		{name: "user catalog", query: "SHOW USERS"},
		{name: "index catalog", query: "SHOW INDEXES"},
		{name: "constraint catalog", query: "SHOW CONSTRAINTS"},
		{name: "database creation", query: "CREATE DATABASE privilege_probe"},
		{name: "database removal", query: "DROP DATABASE privilege_probe"},
		{name: "composite database creation", query: "CREATE COMPOSITE DATABASE privilege_probe"},
		{name: "composite database removal", query: "DROP COMPOSITE DATABASE privilege_probe"},
		{name: "database start", query: "START DATABASE privilege_probe"},
		{name: "database stop", query: "STOP DATABASE privilege_probe"},
		{name: "role creation", query: "CREATE ROLE privilege_probe"},
		{name: "role removal", query: "DROP ROLE privilege_probe"},
		{name: "role rename", query: "RENAME ROLE privilege_probe TO privilege_probe_renamed"},
		{name: "user creation", query: "CREATE USER privilege_probe SET PASSWORD 'secret'"},
		{name: "user removal", query: "DROP USER privilege_probe"},
		{name: "user rename", query: "RENAME USER privilege_probe TO privilege_probe_renamed"},
		{name: "role assignment", query: "GRANT ROLE reader TO privilege_probe"},
		{name: "role removal from user", query: "REVOKE ROLE reader FROM privilege_probe"},
		{name: "user metadata", query: "ALTER USER alice SET TAGS {team: 'analytics'}"},
		{name: "supported privilege catalog", query: "SHOW SUPPORTED PRIVILEGES"},
		{name: "auth configuration", query: "ALTER USER alice SET AUTH 'oidc' { SET ID 'alice' }"},
		{name: "remove auth configuration", query: "ALTER USER alice REMOVE AUTH 'oidc'"},
		{name: "user status", query: "ALTER USER alice SET STATUS SUSPENDED"},
		{name: "home database", query: "ALTER USER alice SET HOME DATABASE analytics"},
		{name: "current graph type", query: "SHOW CURRENT GRAPH TYPE"},
		{name: "alias creation", query: "CREATE ALIAS report FOR DATABASE analytics"},
		{name: "alias alteration", query: "ALTER ALIAS report SET DATABASE TARGET analytics"},
		{name: "alias removal", query: "DROP ALIAS report"},
		{name: "server listing", query: "SHOW SERVERS"},
		{name: "database topology", query: "ALTER DATABASE analytics SET TOPOLOGY 1 PRIMARY 0 SECONDARIES"},
		{name: "database option set", query: "ALTER DATABASE analytics SET OPTION txLogEnrichment 'FULL'"},
		{name: "database option removal", query: "ALTER DATABASE analytics REMOVE OPTION txLogEnrichment"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			requirement, ok := adminPrivilegeRequirement(test.query)
			if !ok {
				t.Fatalf("adminPrivilegeRequirement(%q) returned false", test.query)
			}
			database := "gql"
			if strings.Contains(test.query, "DATABASE analytics") || strings.Contains(test.query, "DATABASE TARGET analytics") {
				database = "analytics"
			}
			server := &Server{
				users:          map[string]User{"alice": {Roles: []string{"operator"}}},
				rolePrivileges: map[string][]Privilege{"operator": {}},
			}
			requester := &connState{principal: "alice", roles: []string{"operator"}, database: database}
			if err := server.authorizeQuery(requester, test.query); err == nil {
				t.Fatal("administrative command succeeded without its mapped privilege")
			}
			grant := Privilege{Effect: "GRANT", Scope: requirement.Scope, Graph: database, Action: requirement.Action}
			if test.name == "database start" || test.name == "database stop" {
				grant.Graph = "privilege_probe"
			}
			grants := []Privilege{grant}
			for _, action := range test.extraActions {
				grants = append(grants, Privilege{Effect: "GRANT", Scope: requirement.Scope, Graph: database, Action: action})
			}
			server.rolePrivileges["operator"] = grants
			if err := server.authorizeQuery(requester, test.query); err != nil {
				t.Fatalf("matching %s/%s grant rejected: %v", requirement.Scope, requirement.Action, err)
			}
			grant.Effect = "DENY"
			server.rolePrivileges["operator"] = append(grants, grant)
			if err := server.authorizeQuery(requester, test.query); err == nil {
				t.Fatal("DENY did not override the mapped grant")
			}
		})
	}
}

func TestSetMergePrivilegeRequirementsResolveParameterMapKeys(t *testing.T) {
	tests := []struct {
		name       string
		query      string
		params     cypher.Params
		want       []privilegeRequirement
		wantAbsent []privilegeRequirement
	}{
		{
			name:  "parameter map keys",
			query: `MATCH (n:Person) SET n += $props RETURN count(n)`,
			params: cypher.Params{"props": map[string]any{
				"name": "Ada", "email": "ada@example.test",
			}},
			want: []privilegeRequirement{
				{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "name"},
				{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "email"},
			},
			wantAbsent: []privilegeRequirement{
				{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "*"},
			},
		},
		{
			name:   "empty parameter map",
			query:  `MATCH (n:Person) SET n += $props RETURN count(n)`,
			params: cypher.Params{"props": map[string]any{}},
			wantAbsent: []privilegeRequirement{
				{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "*"},
			},
		},
		{
			name:   "typed parameter map",
			query:  `MATCH (n:Person) SET n += $props RETURN count(n)`,
			params: cypher.Params{"props": map[string]string{"name": "Ada"}},
			want: []privilegeRequirement{
				{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "name"},
			},
			wantAbsent: []privilegeRequirement{
				{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "*"},
			},
		},
		{
			name:  "literal map",
			query: `MATCH (n:Person) SET n += {name: 'Ada'} RETURN count(n)`,
			want: []privilegeRequirement{
				{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "name"},
			},
			wantAbsent: []privilegeRequirement{
				{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "*"},
			},
		},
		{
			name:   "unknown parameter fails closed",
			query:  `MATCH (n:Person) SET n += $props RETURN count(n)`,
			params: cypher.Params{},
			want: []privilegeRequirement{
				{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "*"},
			},
		},
		{
			name:   "non-map parameter fails closed",
			query:  `MATCH (n:Person) SET n += $props RETURN count(n)`,
			params: cypher.Params{"props": []any{"name"}},
			want: []privilegeRequirement{
				{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "*"},
			},
		},
		{
			name:   "row-dependent map fails closed",
			query:  `MATCH (n:Person), (m:Person) SET n += m.props RETURN count(n)`,
			params: cypher.Params{},
			want: []privilegeRequirement{
				{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "*"},
			},
		},
		{
			name:  "replacement map remains broad because it removes omitted keys",
			query: `MATCH (n:Person) SET n = $props RETURN count(n)`,
			params: cypher.Params{"props": map[string]any{
				"name": "Ada",
			}},
			want: []privilegeRequirement{
				{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "*"},
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			parsed, err := cypher.Parse(test.query)
			if err != nil {
				t.Fatalf("parse query: %v", err)
			}
			got := queryPrivilegeRequirements(parsed, test.query, test.params)
			for _, want := range test.want {
				if !slices.Contains(got, want) {
					t.Errorf("requirements %#v do not contain %#v", got, want)
				}
			}
			for _, absent := range test.wantAbsent {
				if slices.Contains(got, absent) {
					t.Errorf("requirements %#v unexpectedly contain %#v", got, absent)
				}
			}
		})
	}
}

func TestNewDynamicPropertyTokensPreflightIsolatedSnapshot(t *testing.T) {
	database, err := db.OpenSingleFile(filepath.Join(t.TempDir(), "dynamic-property-token.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.Query(`CREATE (:Person {existing: 'value'})`); err != nil {
		t.Fatal(err)
	}
	server := NewServerWithUsers(database, "gql", map[string]User{"admin": {Roles: []string{"admin"}}})
	connection := &connState{principal: "admin", database: "gql"}
	tests := []struct {
		name     string
		query    string
		params   cypher.Params
		want     []string
		resolved bool
	}{
		{
			name:     "new key from parameter map",
			query:    `MATCH (n:Person) SET n += $props`,
			params:   cypher.Params{"props": map[string]any{"newKey": "value"}},
			want:     []string{"newKey"},
			resolved: true,
		},
		{
			name:     "existing key from dynamic property expression",
			query:    `MATCH (n:Person) SET n[$property] = 'value'`,
			params:   cypher.Params{"property": "existing"},
			resolved: true,
		},
		{
			name:     "empty map",
			query:    `MATCH (n:Person) SET n += $props`,
			params:   cypher.Params{"props": map[string]any{}},
			resolved: true,
		},
		{
			name:   "invalid dynamic map fails closed",
			query:  `MATCH (n:Person) SET n += $props`,
			params: cypher.Params{"props": []any{"not-a-map"}},
		},
		{
			name:   "external load is not preflighted",
			query:  `LOAD CSV FROM 'file:///untrusted.csv' AS row MATCH (n:Person) SET n += $props`,
			params: cypher.Params{"props": map[string]any{"newKey": "value"}},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			parsed, err := cypher.Parse(test.query)
			if err != nil {
				t.Fatalf("parse query: %v", err)
			}
			got, resolved := server.newDynamicPropertyTokens(connection, parsed, test.params)
			if resolved != test.resolved || !reflect.DeepEqual(got, test.want) {
				t.Fatalf("new dynamic property tokens = %#v, resolved=%v; want %#v, resolved=%v", got, resolved, test.want, test.resolved)
			}
		})
	}
	_, _, properties := database.SchemaTokens()
	if !slices.Contains(properties, "existing") || slices.Contains(properties, "newKey") {
		t.Fatalf("authorization preflight mutated the real file schema tokens: %#v", properties)
	}

	serverWithoutDatabase := &Server{}
	parsed, err := cypher.Parse(`MATCH (n:Person) SET n += $props`)
	if err != nil {
		t.Fatal(err)
	}
	if _, resolved := serverWithoutDatabase.newDynamicPropertyTokens(connection, parsed, cypher.Params{"props": map[string]any{"newKey": "value"}}); resolved {
		t.Fatal("preflight without a selected database was treated as resolved")
	}
}

func TestRemoveAuthRequiresSetAuthPrivilege(t *testing.T) {
	query := `ALTER USER alice REMOVE AUTH 'native' SET AUTH 'native' { SET PASSWORD 'replacement' }`
	server := &Server{
		users: map[string]User{"operator": {Roles: []string{"operator"}}},
		rolePrivileges: map[string][]Privilege{"operator": {
			{Effect: "GRANT", Scope: "DBMS", Action: "ALTER USER"},
		}},
	}
	requester := &connState{principal: "operator", roles: []string{"operator"}, database: "gql"}
	if got, ok := adminPrivilegeRequirement(query); !ok || got.Action != "SET AUTH" {
		t.Fatalf("REMOVE AUTH requirement = %#v, %v; want SET AUTH", got, ok)
	}
	if err := server.authorizeQuery(requester, query); err != nil {
		t.Fatalf("ALTER USER umbrella grant rejected REMOVE AUTH: %v", err)
	}
	server.rolePrivileges["operator"] = []Privilege{{Effect: "GRANT", Scope: "DBMS", Action: "SET PASSWORDS"}}
	if err := server.authorizeQuery(requester, query); err == nil {
		t.Fatal("SET PASSWORDS alone authorized REMOVE AUTH")
	}
	server.rolePrivileges["operator"] = []Privilege{{Effect: "GRANT", Scope: "DBMS", Action: "SET AUTH"}}
	if err := server.authorizeQuery(requester, query); err != nil {
		t.Fatalf("SET AUTH grant rejected REMOVE AUTH: %v", err)
	}
}

func TestGraphPropertyPrivilegesPersistAcrossServerRestartAndRevoke(t *testing.T) {
	path := t.TempDir()
	open := func() *db.DB {
		database, err := db.Open(path)
		if err != nil {
			t.Fatalf("open database: %v", err)
		}
		return database
	}
	newServer := func(database *db.DB) *Server {
		return NewServerWithUsers(database, "test", map[string]User{
			"admin": {Roles: []string{"admin"}},
		})
	}
	adminQuery := func(server *Server, query string) {
		t.Helper()
		result, handled, err := server.executeAdminQuery(query)
		if err != nil || !handled {
			t.Fatalf("admin query %q: handled=%v err=%v result=%#v", query, handled, err, result)
		}
	}
	queryAllowed := func(server *Server) bool {
		t.Helper()
		user, ok := server.users["property_reader"]
		if !ok {
			t.Fatal("persisted property_reader user is missing")
		}
		granted, denied := server.rolePrivilegeFlagsForUser(user.Roles, "property_reader", "gql",
			privilegeRequirement{Scope: "GRAPH", Action: "READ", EntityKind: "NODE", Element: "Person", Property: "name"})
		return granted && !denied
	}

	database := open()
	if _, err := database.Query(`CREATE (:Person {name: 'Ada', secret: 'private'})`); err != nil {
		t.Fatal(err)
	}
	server := newServer(database)
	for _, query := range []string{
		"CREATE ROLE property_reader",
		"CREATE USER property_reader SET PASSWORD 'reader-secret' CHANGE NOT REQUIRED",
		"GRANT ROLE property_reader TO property_reader",
		"GRANT ACCESS ON DATABASE gql TO property_reader",
		"GRANT TRAVERSE ON GRAPH gql NODES Person TO property_reader",
		"GRANT READ {name} ON GRAPH gql NODES Person TO property_reader",
		"DENY READ {secret} ON GRAPH gql NODES Person TO property_reader",
	} {
		adminQuery(server, query)
	}
	if !queryAllowed(server) {
		t.Fatal("matching graph/property grant was not effective before restart")
	}
	user := server.users["property_reader"]
	requester := &connState{principal: "property_reader", roles: user.Roles, database: "gql"}
	if err := server.authorizeQuery(requester, "MATCH (n:Person) RETURN n.secret"); err != nil {
		t.Fatalf("DENY READ should mask the property rather than reject the query: %v", err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	database = open()
	server = newServer(database)
	if !queryAllowed(server) {
		t.Fatal("persisted graph/property GRANT was not effective after restart")
	}
	user = server.users["property_reader"]
	requester = &connState{principal: "property_reader", roles: user.Roles, database: "gql"}
	if err := server.authorizeQuery(requester, "MATCH (n:Person) RETURN n.secret"); err != nil {
		t.Fatalf("persisted DENY READ should mask the property after restart: %v", err)
	}
	adminQuery(server, "REVOKE GRANT READ {name} ON GRAPH gql NODES Person FROM property_reader")
	if queryAllowed(server) {
		t.Fatal("revoked graph/property GRANT remained effective")
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	database = open()
	defer database.Close()
	server = newServer(database)
	if queryAllowed(server) {
		t.Fatal("revoked graph/property GRANT became effective again after restart")
	}
}

func TestShowServerSingularAliasDispatchAndAuthorization(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if _, err := manager.CreateServer("worker", "localhost:7688"); err != nil {
		t.Fatal(err)
	}
	server := NewServerWithManagerUsers(manager, "test", map[string]User{"viewer": {Roles: []string{"server_viewer"}}})
	requester := &connState{principal: "viewer", roles: []string{"server_viewer"}}
	server.rolePrivileges["server_viewer"] = nil
	for _, query := range []string{"SHOW SERVER", "SHOW SERVER YIELD name RETURN name", "SHOW SERVERS WHERE name = 'worker'"} {
		if err := server.authorizeQuery(requester, query); err == nil {
			t.Errorf("%q authorized without SHOW SERVERS privilege", query)
		}
		result, handled, err := server.executeAdminQueryWithParams(requester, query, nil)
		if err != nil || !handled {
			t.Errorf("%q dispatch: handled=%v err=%v", query, handled, err)
			continue
		}
		if len(result.Rows) == 0 {
			t.Errorf("%q returned no server rows", query)
		}
	}
	server.rolePrivileges["server_viewer"] = []Privilege{{Effect: "GRANT", Scope: "DBMS", Action: "SHOW SERVERS"}}
	for _, query := range []string{"SHOW SERVER", "SHOW SERVER YIELD name RETURN name", "SHOW SERVERS WHERE name = 'worker'"} {
		if err := server.authorizeQuery(requester, query); err != nil {
			t.Errorf("%q rejected despite SHOW SERVERS grant: %v", query, err)
		}
		result, handled, err := server.executeAdminQueryWithParams(requester, query, nil)
		if err != nil || !handled {
			t.Errorf("%q dispatch: handled=%v err=%v", query, handled, err)
		}
		if query == "SHOW SERVER YIELD name RETURN name" && (len(result.Columns) != 1 || result.Columns[0] != "name") {
			t.Errorf("SHOW SERVER YIELD pipeline columns = %v", result.Columns)
		}
	}
}

func TestAlterAliasRequiresAndReportsAliasManagementPrivilege(t *testing.T) {
	const query = "ALTER ALIAS reports SET DATABASE TARGET analytics"
	requirement, ok := adminPrivilegeRequirement(query)
	if !ok || requirement.Scope != "DBMS" || requirement.Action != "ALTER ALIAS" || requirement.Element != "reports" {
		t.Fatalf("ALTER ALIAS requirement = %#v, %v", requirement, ok)
	}
	server := &Server{
		users:          map[string]User{"alice": {Roles: []string{"alias_editor"}}},
		rolePrivileges: map[string][]Privilege{},
	}
	requester := &connState{principal: "alice", roles: []string{"alias_editor"}}
	if err := server.authorizeQuery(requester, query); err == nil {
		t.Fatal("ALTER ALIAS bypassed its DBMS privilege")
	}
	server.rolePrivileges["alias_editor"] = []Privilege{{Effect: "GRANT", Scope: "DBMS", Action: "ALTER ALIAS", Graph: "reports"}}
	if err := server.authorizeQuery(requester, query); err != nil {
		t.Fatalf("matching ALTER ALIAS grant rejected: %v", err)
	}
	server.rolePrivileges["alias_editor"] = append(server.rolePrivileges["alias_editor"], Privilege{Effect: "DENY", Scope: "DBMS", Action: "ALTER ALIAS", Graph: "reports"})
	if err := server.authorizeQuery(requester, query); err == nil {
		t.Fatal("DENY ALTER ALIAS did not override the grant")
	}
	if got := normalizePrivilegeAction("ALTER ALIAS"); got != "ALTER ALIAS" {
		t.Fatalf("ALTER ALIAS normalized to %q", got)
	}
}

func TestDatabaseAndGraphPrivilegesResolveLocalAliases(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	if err := manager.CreateAlias("reports", "analytics"); err != nil {
		t.Fatal(err)
	}
	server := NewServerWithManagerUsers(manager, "test", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}}
	for _, query := range []string{
		`CREATE ROLE alias_scoped`,
		`GRANT ACCESS ON DATABASE reports TO alias_scoped`,
		`GRANT START ON DATABASE reports TO alias_scoped`,
		`GRANT TRAVERSE ON GRAPH reports NODES Person TO alias_scoped`,
	} {
		if _, handled, err := server.executeAdminQueryWithParams(admin, query, nil); err != nil || !handled {
			t.Fatalf("admin query %q handled=%v err=%v", query, handled, err)
		}
	}
	access := privilegeRequirement{Scope: "DATABASE", Action: "ACCESS"}
	if granted, denied := server.rolePrivilegeFlagsForUser([]string{"alias_scoped"}, "admin", "analytics", access); !granted || denied {
		t.Fatalf("alias database grant did not resolve to analytics: granted=%v denied=%v", granted, denied)
	}
	start := privilegeRequirement{Scope: "DATABASE", Action: "START"}
	if granted, denied := server.rolePrivilegeFlagsForUser([]string{"alias_scoped"}, "admin", "analytics", start); !granted || denied {
		t.Fatalf("alias START grant did not resolve to analytics: granted=%v denied=%v", granted, denied)
	}
	if granted, denied := server.rolePrivilegeFlagsForUser([]string{"alias_scoped"}, "admin", "gql", start); granted || denied {
		t.Fatalf("alias START grant leaked to gql: granted=%v denied=%v", granted, denied)
	}
	traverse := privilegeRequirement{Scope: "GRAPH", Action: "TRAVERSE", EntityKind: "NODE", Element: "Person"}
	if granted, denied := server.rolePrivilegeFlagsForUser([]string{"alias_scoped"}, "admin", "analytics", traverse); !granted || denied {
		t.Fatalf("alias graph grant did not resolve to analytics: granted=%v denied=%v", granted, denied)
	}
	commands := server.showPrivileges("alias_scoped", true)
	seenDatabase, seenGraph := false, false
	for _, row := range commands.Rows {
		command := row[0].(string)
		if command == `GRANT ACCESS ON DATABASE analytics TO alias_scoped` {
			seenDatabase = true
		}
		if command == `GRANT TRAVERSE ON GRAPH analytics NODE Person TO alias_scoped` {
			seenGraph = true
		}
	}
	if !seenDatabase || !seenGraph {
		t.Fatalf("SHOW ROLE command view did not show canonical alias targets: %#v", commands.Rows)
	}
}

func TestPluralDatabasePrivilegeSelectorsDeduplicateLocalAliasTargets(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	if err := manager.CreateAlias("reports", "analytics"); err != nil {
		t.Fatal(err)
	}
	server := NewServerWithManagerUsers(manager, "test", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"alias_scoped"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}}
	for _, command := range []string{
		"CREATE ROLE alias_scoped",
		"GRANT ACCESS ON DATABASES reports, analytics TO alias_scoped",
	} {
		if _, handled, err := server.executeAdminQueryWithParams(admin, command, nil); err != nil || !handled {
			t.Fatalf("admin command %q handled=%v err=%v", command, handled, err)
		}
	}
	privileges := server.rolePrivileges["alias_scoped"]
	if len(privileges) != 1 || privileges[0].Graph != "analytics" {
		t.Fatalf("alias and database selectors were not canonicalized/deduplicated: %#v", privileges)
	}
	access := privilegeRequirement{Scope: "DATABASE", Action: "ACCESS"}
	if granted, denied := server.rolePrivilegeFlagsForUser([]string{"alias_scoped"}, "alice", "analytics", access); !granted || denied {
		t.Fatalf("canonical target access = granted:%v denied:%v", granted, denied)
	}
	shown := server.showPrivileges("alias_scoped", true)
	if shown.RowCount() != 1 || shown.Rows[0][0] != "GRANT ACCESS ON DATABASE analytics TO alias_scoped" {
		t.Fatalf("canonical plural-alias privilege command = %#v", shown.Rows)
	}
	if _, handled, err := server.executeAdminQueryWithParams(admin,
		"REVOKE GRANT ACCESS ON DATABASES reports, analytics FROM alias_scoped", nil); err != nil || !handled {
		t.Fatalf("revoke canonical duplicate selectors handled=%v err=%v", handled, err)
	}
	if len(server.rolePrivileges["alias_scoped"]) != 0 {
		t.Fatalf("revoke left canonical alias privilege: %#v", server.rolePrivileges["alias_scoped"])
	}
}

func TestProcedureAuthorizationEnforcesRegisteredExecutionRoles(t *testing.T) {
	cypher.ResetProcedures()
	t.Cleanup(cypher.ResetProcedures)
	cypher.RegisterFn(&cypher.Procedure{
		Name: "test.roleRestricted", RolesExecution: []string{"publisher"},
		Fn: func(*cypher.Tx, []any) ([][]any, error) { return nil, nil },
	})
	query, err := cypher.Parse("CALL test.roleRestricted()")
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{}
	if err := server.authorizeProcedureCalls(&connState{roles: []string{"reader"}}, query); err == nil {
		t.Fatal("procedure with a publisher-only execution role was accepted for reader")
	}
	if err := server.authorizeProcedureCalls(&connState{roles: []string{"publisher"}}, query); err != nil {
		t.Fatalf("publisher was denied registered procedure: %v", err)
	}
}

func TestProcedureAuthorizationSetsBoostDecisionForNonAdminProcedure(t *testing.T) {
	const name = "test.contextualread"
	cypher.ResetProcedures()
	t.Cleanup(cypher.ResetProcedures)
	cypher.RegisterContextualProcedure(&cypher.Procedure{
		Name: name, RolesBoostedExecution: []string{"boosted_reader"},
	}, func(cypher.ProcedureContext, []any) ([][]any, error) { return nil, nil })
	query, err := cypher.Parse("CALL " + name + "()")
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{rolePrivileges: map[string][]Privilege{"caller": {
		{Effect: "GRANT", Scope: "DBMS", Action: "EXECUTE PROCEDURE " + name},
	}}}
	requester := &connState{principal: "alice", roles: []string{"caller"}}
	params := cypher.Params{}
	if err := server.authorizeProcedureCalls(requester, query, params); err != nil {
		t.Fatalf("ordinary procedure execution was rejected: %v", err)
	}
	if boosts := params[cypher.ProcedureBoostsParam].(map[string]bool); boosts[name] {
		t.Fatal("procedure was boosted without EXECUTE BOOSTED PROCEDURE")
	}
	server.rolePrivileges["caller"] = append(server.rolePrivileges["caller"], Privilege{Effect: "GRANT", Scope: "DBMS", Action: "EXECUTE BOOSTED PROCEDURE " + name})
	params = cypher.Params{}
	if err := server.authorizeProcedureCalls(requester, query, params); err != nil {
		t.Fatalf("boosted procedure grant without its configured role was rejected as a call: %v", err)
	}
	if boosts := params[cypher.ProcedureBoostsParam].(map[string]bool); boosts[name] {
		t.Fatal("boosted procedure role restriction was ignored")
	}
	requester.roles = append(requester.roles, "boosted_reader")
	params = cypher.Params{}
	if err := server.authorizeProcedureCalls(requester, query, params); err != nil {
		t.Fatalf("procedure with matching boosted role was rejected: %v", err)
	}
	if boosts := params[cypher.ProcedureBoostsParam].(map[string]bool); !boosts[name] {
		t.Fatal("authorized boosted procedure did not receive boosted execution")
	}
	server.rolePrivileges["caller"] = []Privilege{{Effect: "GRANT", Scope: "DBMS", Action: "ALL DBMS PRIVILEGES"}}
	params = cypher.Params{}
	if err := server.authorizeProcedureCalls(requester, query, params); err != nil {
		t.Fatalf("ALL DBMS PRIVILEGES did not authorize contextual procedure: %v", err)
	}
	if boosts := params[cypher.ProcedureBoostsParam].(map[string]bool); !boosts[name] {
		t.Fatal("ALL DBMS PRIVILEGES did not include boosted procedure execution")
	}
	server.rolePrivileges["caller"] = append(server.rolePrivileges["caller"], Privilege{Effect: "DENY", Scope: "DBMS", Action: "EXECUTE BOOSTED PROCEDURE " + name})
	params = cypher.Params{}
	if err := server.authorizeProcedureCalls(requester, query, params); err != nil {
		t.Fatalf("DENY EXECUTE BOOSTED should retain ordinary invocation: %v", err)
	}
	if boosts := params[cypher.ProcedureBoostsParam].(map[string]bool); boosts[name] {
		t.Fatal("DENY EXECUTE BOOSTED did not remove procedure boost")
	}
}

func TestAdministrativeProcedureBoostRequiresRegisteredBoostedRole(t *testing.T) {
	const name = "test.roleRestrictedAdmin"
	cypher.ResetProcedures()
	t.Cleanup(cypher.ResetProcedures)
	cypher.RegisterFn(&cypher.Procedure{
		Name: name, Admin: true,
		RolesExecution: []string{"caller"}, RolesBoostedExecution: []string{"boosted"},
		Fn: func(*cypher.Tx, []any) ([][]any, error) { return nil, nil },
	})
	query, err := cypher.Parse("CALL " + name + "()")
	if err != nil {
		t.Fatal(err)
	}
	privileges := []Privilege{
		{Effect: "GRANT", Scope: "DBMS", Action: "EXECUTE PROCEDURE " + name},
		{Effect: "GRANT", Scope: "DBMS", Action: "EXECUTE BOOSTED PROCEDURE " + name},
	}
	server := &Server{rolePrivileges: map[string][]Privilege{"caller": privileges}}
	requester := &connState{principal: "alice", roles: []string{"caller"}}
	if err := server.authorizeProcedureCalls(requester, query); err == nil {
		t.Fatal("boosted execution ignored the procedure's rolesBoostedExecution restriction")
	}
	requester.roles = append(requester.roles, "boosted")
	if err := server.authorizeProcedureCalls(requester, query); err != nil {
		t.Fatalf("registered boosted role with both execute privileges was rejected: %v", err)
	}
	requester.roles = []string{"boosted"}
	if err := server.authorizeProcedureCalls(requester, query); err == nil {
		t.Fatal("rolesBoostedExecution incorrectly bypassed the procedure's rolesExecution restriction")
	}
}

func TestRoutingTableProcedureRequiresAdministrativeProcedurePrivilege(t *testing.T) {
	server := &Server{rolePrivileges: map[string][]Privilege{"reader": {}}}
	requester := &connState{principal: "alice", roles: []string{"reader"}}
	query, err := cypher.Parse(`CALL dbms.routing.getRoutingTable({address: 'localhost:7687'})`)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.authorizeProcedureCalls(requester, query); err == nil {
		t.Fatal("routing-table procedure ran without an administrative procedure privilege")
	}
	server.rolePrivileges["reader"] = []Privilege{{Effect: "GRANT", Scope: "DBMS", Action: "EXECUTE ADMIN PROCEDURES"}}
	if err := server.authorizeProcedureCalls(requester, query); err != nil {
		t.Fatalf("EXECUTE ADMIN PROCEDURES did not authorize routing table: %v", err)
	}
	server.rolePrivileges["reader"] = append(server.rolePrivileges["reader"], Privilege{Effect: "DENY", Scope: "DBMS", Action: "EXECUTE BOOSTED PROCEDURE dbms.routing.getRoutingTable"})
	if err := server.authorizeProcedureCalls(requester, query); err == nil {
		t.Fatal("DENY EXECUTE BOOSTED PROCEDURE did not override EXECUTE ADMIN PROCEDURES")
	}
	server.rolePrivileges["reader"] = []Privilege{{Effect: "GRANT", Scope: "DBMS", Action: "EXECUTE ADMIN PROCEDURES"}}
	server.rolePrivileges["reader"] = append(server.rolePrivileges["reader"], Privilege{Effect: "DENY", Scope: "DBMS", Action: "EXECUTE ADMIN PROCEDURES"})
	if err := server.authorizeProcedureCalls(requester, query); err == nil {
		t.Fatal("DENY EXECUTE ADMIN PROCEDURES did not override the grant")
	}

	legacyQuery, err := cypher.Parse(`CALL dbms.cluster.routing.getRoutingTable({address: 'localhost:7687'})`)
	if err != nil {
		t.Fatal(err)
	}
	server.rolePrivileges["reader"] = []Privilege{{Effect: "GRANT", Scope: "DBMS", Action: "EXECUTE ADMIN PROCEDURES"}}
	if err := server.authorizeProcedureCalls(requester, legacyQuery); err != nil {
		t.Fatalf("administrative privilege did not authorize deprecated routing alias: %v", err)
	}
}

func TestSchedulerIntrospectionProceduresRequireAdministrativePrivilege(t *testing.T) {
	server := &Server{rolePrivileges: map[string][]Privilege{"reader": {}}}
	requester := &connState{principal: "alice", roles: []string{"reader"}}
	for _, name := range []string{
		"dbms.scheduler.groups",
		"dbms.scheduler.jobs",
		"dbms.scheduler.failedJobs",
	} {
		t.Run(name, func(t *testing.T) {
			query, err := cypher.Parse("CALL " + name + "()")
			if err != nil {
				t.Fatal(err)
			}
			if err := server.authorizeProcedureCalls(requester, query); err == nil {
				t.Fatal("scheduler introspection was authorized without EXECUTE ADMIN PROCEDURES")
			}
			server.rolePrivileges["reader"] = []Privilege{{Effect: "GRANT", Scope: "DBMS", Action: "EXECUTE ADMIN PROCEDURES"}}
			if err := server.authorizeProcedureCalls(requester, query); err != nil {
				t.Fatalf("EXECUTE ADMIN PROCEDURES did not authorize scheduler introspection: %v", err)
			}
			server.rolePrivileges["reader"] = append(server.rolePrivileges["reader"], Privilege{Effect: "DENY", Scope: "DBMS", Action: "EXECUTE ADMIN PROCEDURES"})
			if err := server.authorizeProcedureCalls(requester, query); err == nil {
				t.Fatal("DENY EXECUTE ADMIN PROCEDURES did not override the grant")
			}
			server.rolePrivileges["reader"] = nil
		})
	}
}

func TestPromoteReplicaProcedureRequiresAdministrativeProcedurePrivilege(t *testing.T) {
	server := &Server{rolePrivileges: map[string][]Privilege{"operator": {}}}
	requester := &connState{principal: "alice", roles: []string{"operator"}}
	query, err := cypher.Parse(`CALL dbms.promoteReplicaDatabase('analytics', {})`)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.authorizeProcedureCalls(requester, query); err == nil {
		t.Fatal("replica promotion was authorized without an administrative procedure privilege")
	}
	server.rolePrivileges["operator"] = []Privilege{{Effect: "GRANT", Scope: "DBMS", Action: "EXECUTE ADMIN PROCEDURES"}}
	if err := server.authorizeProcedureCalls(requester, query); err != nil {
		t.Fatalf("EXECUTE ADMIN PROCEDURES did not authorize replica promotion: %v", err)
	}
	server.rolePrivileges["operator"] = append(server.rolePrivileges["operator"], Privilege{Effect: "DENY", Scope: "DBMS", Action: "EXECUTE ADMIN PROCEDURES"})
	if err := server.authorizeProcedureCalls(requester, query); err == nil {
		t.Fatal("DENY EXECUTE ADMIN PROCEDURES did not block replica promotion")
	}
}

func TestWriteSecretsPrivilegeIsGrantableAndEnforcedAsDBMSAction(t *testing.T) {
	server := &Server{
		users: map[string]User{"root": {Roles: []string{"admin"}}},
		rolePrivileges: map[string][]Privilege{
			"secret_writer": {}, "syntax_role": {},
		},
	}
	if got := normalizePrivilegeAction("WRITE SECRETS"); got != "WRITE SECRETS" {
		t.Fatalf("WRITE SECRETS normalized to %q", got)
	}
	result := showSupportedPrivileges()
	found := false
	for _, row := range result.Rows {
		if row[0] == "write secrets" {
			found = row[2] == "dbms" && row[1] == nil && row[3] == nil && strings.Contains(strings.ToLower(row[4].(string)), "secret")
			break
		}
	}
	if !found {
		t.Fatal("SHOW SUPPORTED PRIVILEGES omitted the DBMS WRITE SECRETS action")
	}
	admin := &connState{principal: "root", roles: []string{"admin"}}
	if _, handled, err := server.executeAdminQueryWithParams(admin, "GRANT WRITE SECRETS ON DBMS TO syntax_role", nil); err != nil || !handled {
		t.Fatalf("GRANT WRITE SECRETS Cypher command handled=%v err=%v", handled, err)
	}
	if privileges := server.rolePrivileges["syntax_role"]; len(privileges) != 1 || privileges[0].Action != "WRITE SECRETS" || privileges[0].Scope != "DBMS" {
		t.Fatalf("GRANT WRITE SECRETS stored %#v", privileges)
	}
	if _, handled, err := server.changePrivilege("GRANT", "WRITE SECRETS", "DBMS", "", "", "", "secret_writer"); err != nil || !handled {
		t.Fatalf("GRANT WRITE SECRETS handled=%v err=%v", handled, err)
	}
	check := privilegeRequirement{Scope: "DBMS", Action: "WRITE SECRETS"}
	granted, denied := server.rolePrivilegeFlagsForUser([]string{"secret_writer"}, "alice", "", check)
	if !granted || denied {
		t.Fatalf("WRITE SECRETS grant flags = %v/%v", granted, denied)
	}
	if !privilegeActionCovers("ALL DBMS PRIVILEGES", "WRITE SECRETS") {
		t.Fatal("ALL DBMS PRIVILEGES did not include WRITE SECRETS")
	}
	for _, scope := range []string{"DATABASE", "GRAPH"} {
		if _, handled, err := server.changePrivilege("GRANT", "WRITE SECRETS", scope, "gql", "", "", "secret_writer"); !handled || err == nil {
			t.Errorf("WRITE SECRETS was accepted at %s scope: handled=%v err=%v", scope, handled, err)
		}
	}
	if _, handled, err := server.changePrivilege("DENY", "WRITE SECRETS", "DBMS", "", "", "", "secret_writer"); err != nil || !handled {
		t.Fatalf("DENY WRITE SECRETS handled=%v err=%v", handled, err)
	}
	granted, denied = server.rolePrivilegeFlagsForUser([]string{"secret_writer"}, "alice", "", check)
	if !granted || !denied {
		t.Fatalf("DENY WRITE SECRETS flags = %v/%v, want DENY to override a retained GRANT", granted, denied)
	}
}

func TestProcedureAuthorizationEnforcesWriteSecretsBeforeInvocation(t *testing.T) {
	const name = "test.writeSecret"
	cypher.ResetProcedures()
	t.Cleanup(cypher.ResetProcedures)
	cypher.RegisterFn(&cypher.Procedure{
		Name: name, Mode: cypher.TxWrite, WritesSecrets: true,
		Fn: func(*cypher.Tx, []any) ([][]any, error) { return nil, nil },
	})
	query, err := cypher.Parse("CALL " + name + "()")
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{rolePrivileges: map[string][]Privilege{"writer": {
		{Effect: "GRANT", Scope: "DBMS", Action: "EXECUTE PROCEDURE " + strings.ToUpper(name)},
	}}}
	requester := &connState{principal: "alice", roles: []string{"writer"}}
	if err := server.authorizeProcedureCalls(requester, query); err == nil || !strings.Contains(err.Error(), "WRITE SECRETS") {
		t.Fatalf("procedure without WRITE SECRETS returned %v", err)
	}
	server.rolePrivileges["writer"] = append(server.rolePrivileges["writer"], Privilege{Effect: "GRANT", Scope: "DBMS", Action: "WRITE SECRETS"})
	if err := server.authorizeProcedureCalls(requester, query); err != nil {
		t.Fatalf("WRITE SECRETS grant did not authorize secret-writing procedure: %v", err)
	}
	server.rolePrivileges["writer"] = append(server.rolePrivileges["writer"], Privilege{Effect: "DENY", Scope: "DBMS", Action: "WRITE SECRETS"})
	if err := server.authorizeProcedureCalls(requester, query); err == nil {
		t.Fatal("DENY WRITE SECRETS did not override the grant")
	}
}

func TestSecretPrivilegeSelectorAndManagementHierarchy(t *testing.T) {
	server := &Server{rolePrivileges: map[string][]Privilege{
		"vault_reader":  {},
		"vault_manager": {},
	}}
	if _, handled, err := server.changePrivilege("GRANT", "READ SECRETS {vault-key}", "DBMS", "", "", "", "vault_reader"); !handled || err != nil {
		t.Fatalf("grant selected READ SECRETS: handled=%v err=%v", handled, err)
	}
	readRequirement := func(secret string) privilegeRequirement {
		return privilegeRequirement{Scope: "DBMS", Action: "READ SECRETS", Element: secret}
	}
	granted, denied := server.rolePrivilegeFlagsForUser([]string{"vault_reader"}, "alice", "", readRequirement("vault-key"))
	if !granted || denied {
		t.Fatalf("selected secret grant flags = %v/%v", granted, denied)
	}
	granted, denied = server.rolePrivilegeFlagsForUser([]string{"vault_reader"}, "alice", "", readRequirement("other-key"))
	if granted || denied {
		t.Fatalf("secret selector leaked to an unselected secret: %v/%v", granted, denied)
	}
	if _, handled, err := server.changePrivilege("GRANT", "SECRETS MANAGEMENT", "DBMS", "", "", "", "vault_manager"); !handled || err != nil {
		t.Fatalf("grant SECRETS MANAGEMENT: handled=%v err=%v", handled, err)
	}
	for _, requirement := range []privilegeRequirement{
		readRequirement("vault-key"),
		{Scope: "DBMS", Action: "SHOW SECRETS"},
		{Scope: "DBMS", Action: "WRITE SECRETS"},
	} {
		granted, denied = server.rolePrivilegeFlagsForUser([]string{"vault_manager"}, "alice", "", requirement)
		if !granted || denied {
			t.Errorf("SECRETS MANAGEMENT did not authorize %#v: %v/%v", requirement, granted, denied)
		}
	}
	if _, handled, err := server.changePrivilege("DENY", "READ SECRETS {vault-key}", "DBMS", "", "", "", "vault_manager"); !handled || err != nil {
		t.Fatalf("deny selected READ SECRETS: handled=%v err=%v", handled, err)
	}
	granted, denied = server.rolePrivilegeFlagsForUser([]string{"vault_manager"}, "alice", "", readRequirement("vault-key"))
	if !granted || !denied {
		t.Fatalf("specific secret DENY must override aggregate grant: %v/%v", granted, denied)
	}
	for _, action := range []string{"READ SECRETS", "SHOW SECRETS", "SECRETS MANAGEMENT"} {
		if _, handled, err := server.changePrivilege("GRANT", action, "DATABASE", "gql", "", "", "vault_manager"); !handled || err == nil {
			t.Errorf("%s was accepted at DATABASE scope: handled=%v err=%v", action, handled, err)
		}
	}
	if _, handled, err := server.changePrivilege("GRANT", "READ SECRETS", "DBMS", "", "", "", "vault_reader"); !handled || err == nil {
		t.Errorf("READ SECRETS without a selector was accepted: handled=%v err=%v", handled, err)
	}
}

func TestListTransactionsProcedureDefersToPerTransactionAuthorization(t *testing.T) {
	query, err := cypher.Parse("CALL dbms.listTransactions()")
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{
		users:          map[string]User{"alice": {Roles: []string{"monitor"}}},
		rolePrivileges: map[string][]Privilege{"monitor": {}},
	}
	requester := &connState{principal: "alice", roles: []string{"monitor"}, database: "gql"}
	if err := server.authorizeProcedureCalls(requester, query); err != nil {
		t.Fatalf("listTransactions without transaction privilege was rejected before owner filtering: %v", err)
	}
	server.rolePrivileges["monitor"] = append(server.rolePrivileges["monitor"], Privilege{
		Effect: "GRANT", Scope: "DATABASE", Graph: "gql", Action: "SHOW TRANSACTION", Users: []string{"bob"},
	})
	if err := server.authorizeProcedureCalls(requester, query); err != nil {
		t.Fatalf("listTransactions with a SHOW TRANSACTION grant scoped to another user: %v", err)
	}
	server.rolePrivileges["monitor"] = append(server.rolePrivileges["monitor"], Privilege{
		Effect: "DENY", Scope: "DATABASE", Graph: "gql", Action: "SHOW TRANSACTION",
	})
	if err := server.authorizeProcedureCalls(requester, query); err != nil {
		t.Fatalf("listTransactions DENY should be enforced per row, not as a procedure preflight: %v", err)
	}
}

func TestAuthorizeProcedureCallsIgnoresMissingContext(t *testing.T) {
	server := &Server{}
	if err := server.authorizeProcedureCalls(nil, &cypher.Query{}); err != nil {
		t.Fatalf("nil requester should not trigger procedure authorization: %v", err)
	}
	if err := server.authorizeProcedureCalls(&connState{}, nil); err != nil {
		t.Fatalf("nil query should not trigger procedure authorization: %v", err)
	}
}

func TestDeprecatedKillProceduresDeferToPerTransactionAuthorization(t *testing.T) {
	server := &Server{
		users:          map[string]User{"alice": {Roles: []string{"monitor"}}},
		rolePrivileges: map[string][]Privilege{"monitor": {}},
	}
	requester := &connState{principal: "alice", roles: []string{"monitor"}, database: "gql"}
	for _, name := range []string{"dbms.killTransaction", "dbms.killTransactions", "dbms.killQuery", "dbms.killQueries"} {
		query, err := cypher.Parse("CALL " + name + "(\"missing\")")
		if err != nil {
			t.Fatal(err)
		}
		if err := server.authorizeProcedureCalls(requester, query); err != nil {
			t.Errorf("%s was rejected before resolving the target transaction: %v", name, err)
		}
	}
	server.rolePrivileges["monitor"] = append(server.rolePrivileges["monitor"], Privilege{
		Effect: "GRANT", Scope: "DATABASE", Graph: "gql", Action: "TERMINATE TRANSACTION", Users: []string{"bob"},
	})
	for _, name := range []string{"dbms.killTransaction", "dbms.killTransactions", "dbms.killQuery", "dbms.killQueries"} {
		query, _ := cypher.Parse("CALL " + name + "(\"missing\")")
		if err := server.authorizeProcedureCalls(requester, query); err != nil {
			t.Errorf("%s with a target-user-scoped privilege: %v", name, err)
		}
	}
	server.rolePrivileges["monitor"] = append(server.rolePrivileges["monitor"], Privilege{
		Effect: "DENY", Scope: "DATABASE", Graph: "gql", Action: "TERMINATE TRANSACTION",
	})
	query, _ := cypher.Parse("CALL dbms.killTransaction(\"missing\")")
	if err := server.authorizeProcedureCalls(requester, query); err != nil {
		t.Fatalf("DENY TERMINATE TRANSACTION should be enforced against the resolved target: %v", err)
	}
}

func TestUserFunctionAuthorizationRequiresMatchingDBMSPrivilege(t *testing.T) {
	const name = "app.authorized"
	cypher.UnregisterUserFunction(name)
	t.Cleanup(func() { cypher.UnregisterUserFunction(name) })
	if err := cypher.RegisterUserFunction(name, "", "app.authorized(value :: INTEGER) :: INTEGER", "INTEGER", 1, 1, []string{"reader"}, func(args []any) (any, error) {
		return args[0], nil
	}); err != nil {
		t.Fatal(err)
	}
	server := &Server{rolePrivileges: map[string][]Privilege{"public": {}}}
	cs := &connState{principal: "alice", roles: []string{"reader"}}
	query := `RETURN app.authorized(1)`
	authorize := func() error {
		params := cypher.Params{}
		if err := server.authorizeUserFunctionCalls(cs, query, params); err != nil {
			return err
		}
		check, ok := params[cypher.UserFunctionAuthorizerParam].(cypher.UserFunctionAuthorizer)
		if !ok {
			return fmt.Errorf("user-function authorizer was not installed")
		}
		_, err := check(name)
		return err
	}
	if err := authorize(); err == nil {
		t.Fatal("user-defined function ran after the PUBLIC execute grant was revoked")
	}
	cs.roles = []string{"writer"}
	if err := authorize(); err == nil || !strings.Contains(err.Error(), "current user roles") {
		t.Fatalf("user-defined function with a disallowed execution role error = %v", err)
	}
	cs.roles = []string{"reader"}
	server.rolePrivileges = map[string][]Privilege{"reader": {
		{Effect: "GRANT", Scope: "DBMS", Action: "EXECUTE USER DEFINED FUNCTION app.*"},
	}}
	if err := authorize(); err != nil {
		t.Fatalf("matching user-function grant was rejected: %v", err)
	}
	server.rolePrivileges["reader"] = append(server.rolePrivileges["reader"], Privilege{Effect: "DENY", Scope: "DBMS", Action: "EXECUTE USER DEFINED FUNCTION app.authorized"})
	if err := authorize(); err == nil {
		t.Fatal("DENY did not override the user-function grant")
	}
	if err := server.authorizeUserFunctionCalls(cs, `CALL app.authorized()`); err != nil {
		t.Fatalf("procedure invocation was misidentified as a function call: %v", err)
	}
}

func TestShowYieldFilterRequiresUserFunctionPrivilege(t *testing.T) {
	const functionName = "test.adminShowFilter"
	cypher.UnregisterUserFunction(functionName)
	t.Cleanup(func() { cypher.UnregisterUserFunction(functionName) })
	calls := 0
	if err := cypher.RegisterUserFunction(functionName, "", "test.adminShowFilter(value :: STRING) :: BOOLEAN", "BOOLEAN", 1, 1, nil, func(args []any) (any, error) {
		calls++
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}

	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.Query(`CREATE (:Person {name: "Ada"})`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE RANGE INDEX person_name FOR (n:Person) ON (n.name)`); err != nil {
		t.Fatal(err)
	}
	server := NewServerWithUsers(database, "gql", map[string]User{
		"root":  {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"index_viewer"}},
	})
	server.rolePrivileges["public"] = nil
	server.rolePrivileges["index_viewer"] = []Privilege{{Effect: "GRANT", Scope: "DATABASE", Graph: "gql", Action: "SHOW INDEX"}}
	alice := &connState{principal: "alice", roles: []string{"index_viewer"}, database: "gql"}
	query := `SHOW INDEXES YIELD name WHERE test.adminShowFilter(name) RETURN name`
	functions, err := cypher.UserDefinedFunctionsCalled(query)
	if err != nil || len(functions) != 1 || functions[0].Name != functionName {
		t.Fatalf("SHOW pipeline function scan = %#v, err=%v", functions, err)
	}
	if requirement, ok := adminPrivilegeRequirement(query); !ok || requirement.Action != "SHOW INDEX" {
		t.Fatalf("SHOW pipeline admin requirement = %#v, %v", requirement, ok)
	}
	params := cypher.Params{}
	if err := server.authorizeUserFunctionCalls(alice, query, params); err != nil {
		t.Fatalf("install SHOW pipeline function authorizer: %v", err)
	}
	checkFunction, ok := params[cypher.UserFunctionAuthorizerParam].(cypher.UserFunctionAuthorizer)
	if !ok {
		t.Fatal("SHOW pipeline function authorizer was not installed")
	}
	if _, err := checkFunction(functionName); err == nil {
		t.Fatal("direct user-defined-function authorization unexpectedly succeeded")
	}

	showParams := cypher.Params{}
	if err := server.authorizeQueryWithParams(alice, query, showParams); err != nil {
		t.Fatalf("SHOW pipeline should defer UDF authorization until evaluation: %v", err)
	}
	showAuthorize, ok := showParams[cypher.UserFunctionAuthorizerParam].(cypher.UserFunctionAuthorizer)
	if !ok {
		t.Fatal("SHOW pipeline function authorizer was not installed")
	}
	if _, err := showAuthorize(functions[0].Name); err == nil || !strings.Contains(err.Error(), "EXECUTE USER DEFINED FUNCTION") {
		t.Fatalf("SHOW filter without function privilege error = %v", err)
	}
	if calls != 0 {
		t.Fatalf("authorization invoked the user-defined function %d times", calls)
	}

	server.rolePrivileges["index_viewer"] = append(server.rolePrivileges["index_viewer"], Privilege{
		Effect: "GRANT", Scope: "DBMS", Action: "EXECUTE USER DEFINED FUNCTION test.adminShowFilter",
	})
	showParams = cypher.Params{}
	if err := server.authorizeQueryWithParams(alice, query, showParams); err != nil {
		t.Fatalf("SHOW filter with matching function privilege: %v", err)
	}
	showAuthorize, ok = showParams[cypher.UserFunctionAuthorizerParam].(cypher.UserFunctionAuthorizer)
	if !ok {
		t.Fatal("SHOW pipeline function authorizer was not installed after the grant")
	}
	if _, err := showAuthorize(functions[0].Name); err != nil {
		t.Fatalf("SHOW filter function authorization with matching grant: %v", err)
	}
	generalQuery := `SHOW INDEXES YIELD name WITH test.adminShowFilter(name) AS accepted RETURN accepted`
	if err := server.authorizeQueryWithParams(alice, generalQuery, cypher.Params{}); err != nil {
		t.Fatalf("general SHOW pipeline with matching function privilege: %v", err)
	}
	if calls != 0 {
		t.Fatalf("authorization invoked the user-defined function %d times", calls)
	}
	result, err := database.Query(generalQuery)
	if err != nil || result.RowCount() == 0 || calls == 0 {
		t.Fatalf("authorized general SHOW pipeline = %#v, calls=%d, err=%v", result, calls, err)
	}
}

func TestUserAggregateAuthorizationRequiresMatchingDBMSPrivilege(t *testing.T) {
	const name = "app.aggregateAuthorized"
	cypher.UnregisterUserAggregateFunction(name)
	t.Cleanup(func() { cypher.UnregisterUserAggregateFunction(name) })
	if err := cypher.RegisterUserAggregateFunction(name, "", "app.aggregateAuthorized(value :: INTEGER) :: INTEGER", "INTEGER", 1, 1, []string{"reader"}, nil,
		func() any { return int64(0) },
		func(state any, args []any) (any, error) { return state.(int64) + args[0].(int64), nil },
		func(state any) (any, error) { return state, nil },
	); err != nil {
		t.Fatal(err)
	}
	server := &Server{rolePrivileges: map[string][]Privilege{"public": {}}}
	cs := &connState{principal: "alice", roles: []string{"reader"}}
	query := `UNWIND [1, 2] AS n RETURN app.aggregateAuthorized(n)`
	authorize := func() error {
		params := cypher.Params{}
		if err := server.authorizeUserFunctionCalls(cs, query, params); err != nil {
			return err
		}
		check, ok := params[cypher.UserFunctionAuthorizerParam].(cypher.UserFunctionAuthorizer)
		if !ok {
			return fmt.Errorf("user-function authorizer was not installed")
		}
		_, err := check(name)
		return err
	}
	if err := authorize(); err == nil {
		t.Fatal("user aggregate ran after the PUBLIC execute grant was revoked")
	}
	cs.roles = []string{"writer"}
	if err := authorize(); err == nil || !strings.Contains(err.Error(), "current user roles") {
		t.Fatalf("user aggregate with a disallowed execution role error = %v", err)
	}
	cs.roles = []string{"reader"}
	server.rolePrivileges["reader"] = []Privilege{{Effect: "GRANT", Scope: "DBMS", Action: "EXECUTE USER DEFINED FUNCTION app.*"}}
	if err := authorize(); err != nil {
		t.Fatalf("matching user aggregate grant was rejected: %v", err)
	}
	server.rolePrivileges["reader"] = append(server.rolePrivileges["reader"], Privilege{Effect: "DENY", Scope: "DBMS", Action: "EXECUTE USER DEFINED FUNCTION app.aggregateAuthorized"})
	if err := authorize(); err == nil {
		t.Fatal("DENY did not override user aggregate grant")
	}
}

func TestPrivilegeParsingAndRendering(t *testing.T) {
	t.Run("action selectors preserve identifier case", func(t *testing.T) {
		action, properties, users := parsePrivilegeAction("READ {CamelCase, `emailAddress`} (Alice, bob)")
		if action != "READ" || len(properties) != 2 || properties[0] != "CamelCase" || properties[1] != "emailAddress" || len(users) != 2 || users[0] != "Alice" || users[1] != "bob" {
			t.Fatalf("parsed privilege = action %q properties %v users %v", action, properties, users)
		}
	})
	t.Run("escaped quoted names are decoded", func(t *testing.T) {
		action, properties, users := parsePrivilegeAction("READ {`e``mail`, `given``name`} (`al``ice`)")
		if action != "READ" || len(properties) != 2 || properties[0] != "e`mail" || properties[1] != "given`name" || len(users) != 1 || users[0] != "al`ice" {
			t.Fatalf("escaped quoted privilege names = action %q properties %v users %v", action, properties, users)
		}
	})
	if action, _, _ := parsePrivilegeAction("ALL"); action != "ALL GRAPH PRIVILEGES" {
		t.Fatalf("ALL action = %q", action)
	}
	if action, properties, users := parsePrivilegeAction("READ {broken"); action != "READ {BROKEN" || len(properties) != 0 || len(users) != 0 {
		t.Fatalf("malformed property selector = %q, %v, %v", action, properties, users)
	}
	for _, action := range []string{
		"ALL GRAPH PRIVILEGES", "ALL DATABASE PRIVILEGES", "ALL DBMS PRIVILEGES", "READ", "TRAVERSE", "MATCH", "CREATE", "DELETE", "WRITE", "MERGE", "SET LABEL", "REMOVE LABEL", "SET PROPERTY", "REMOVE PROPERTY", "ACCESS", "START", "STOP", "CREATE DATABASE", "DROP DATABASE", "ALTER DATABASE", "SET DATABASE ACCESS", "SET DATABASE DEFAULT LANGUAGE", "ALTER COMPOSITE DATABASE", "COMPOSITE DATABASE MANAGEMENT", "CREATE ALIAS", "ALTER ALIAS", "DROP ALIAS", "SHOW DATABASE", "CREATE INDEX", "DROP INDEX", "SHOW INDEX", "CREATE CONSTRAINT", "DROP CONSTRAINT", "SHOW CONSTRAINT", "NAME MANAGEMENT", "CREATE NEW LABEL", "CREATE NEW TYPE", "CREATE NEW NAME", "INDEX MANAGEMENT", "CONSTRAINT MANAGEMENT", "DATABASE MANAGEMENT", "TRANSACTION MANAGEMENT", "SHOW TRANSACTION", "TERMINATE TRANSACTION", "CREATE ROLE", "DROP ROLE", "RENAME ROLE", "ASSIGN ROLE", "REMOVE ROLE", "SHOW ROLE", "ROLE MANAGEMENT", "CREATE USER", "ALTER USER", "DROP USER", "SHOW USER", "SHOW USER CREDENTIALS", "SET USER METADATA", "SHOW USER METADATA", "USER METADATA MANAGEMENT", "IMPERSONATE", "USER MANAGEMENT", "ASSIGN PRIVILEGE", "REMOVE PRIVILEGE", "SHOW PRIVILEGE", "PRIVILEGE MANAGEMENT", "CREATE SERVER", "ENABLE SERVER", "ALTER SERVER", "DROP SERVER", "RENAME SERVER", "REALLOCATE DATABASE", "DEALLOCATE DATABASE", "SHOW SERVERS", "SERVER MANAGEMENT", "ALIAS MANAGEMENT", "SHOW SETTING", "READ SECRETS", "SHOW SECRETS", "SECRETS MANAGEMENT", "WRITE SECRETS", "EXECUTE ADMIN PROCEDURES",
	} {
		if got := normalizePrivilegeAction(action); got != action {
			t.Errorf("normalizePrivilegeAction(%q) = %q", action, got)
		}
	}
	if privilegeActionCovers("USER MANAGEMENT", "SET USER METADATA") {
		t.Fatal("USER MANAGEMENT must not imply the separate SET USER METADATA privilege")
	}
	if !privilegeActionCovers("USER METADATA MANAGEMENT", "SET USER METADATA") || !privilegeActionCovers("USER METADATA MANAGEMENT", "SHOW USER METADATA") {
		t.Fatal("USER METADATA MANAGEMENT must imply both metadata sub-privileges")
	}
	for _, action := range []string{"READ SECRETS", "SHOW SECRETS", "WRITE SECRETS"} {
		if !privilegeActionCovers("SECRETS MANAGEMENT", action) {
			t.Errorf("SECRETS MANAGEMENT must imply %s", action)
		}
	}
	if action, properties, _ := parsePrivilegeAction("READ SECRETS {vault-key, `oauth``client`}"); action != "READ SECRETS" || !reflect.DeepEqual(properties, []string{"vault-key", "oauth`client"}) {
		t.Errorf("secret read selector = %q %v", action, properties)
	}
	if got := normalizePrivilegeAction("EXECUTE ADMIN PROCEDURE"); got != "EXECUTE ADMIN PROCEDURES" {
		t.Errorf("legacy admin-procedure action = %q", got)
	}
	if got := normalizePrivilegeAction("NOT A PRIVILEGE"); got != "" {
		t.Errorf("unsupported action normalized as %q", got)
	}
	for input, want := range map[string]string{
		"SHOW SERVER": "SHOW SERVERS", "SHOW SERVERS": "SHOW SERVERS", "REALLOCATE DATABASES": "REALLOCATE DATABASE", "DEALLOCATE DATABASES": "DEALLOCATE DATABASE",
		"CREATE NEW NODE LABEL": "CREATE NEW LABEL", "CREATE NEW NODE LABELS": "CREATE NEW LABEL", "CREATE NEW LABELS": "CREATE NEW LABEL",
		"CREATE NEW RELATIONSHIP TYPE": "CREATE NEW TYPE", "CREATE NEW RELATIONSHIP TYPES": "CREATE NEW TYPE", "CREATE NEW TYPES": "CREATE NEW TYPE",
		"CREATE NEW PROPERTY NAME": "CREATE NEW NAME", "CREATE NEW PROPERTY NAMES": "CREATE NEW NAME", "CREATE NEW NAMES": "CREATE NEW NAME",
		"SHOW USER CREDENTIAL": "SHOW USER CREDENTIALS", "SHOW USER CREDENTIALS": "SHOW USER CREDENTIALS",
		"EXECUTE USER DEFINED FUNCTIONS app.*":          "EXECUTE USER DEFINED FUNCTION APP.*",
		"EXECUTE BOOSTED USER DEFINED FUNCTION app.fn":  "EXECUTE BOOSTED USER DEFINED FUNCTION APP.FN",
		"EXECUTE FUNCTION app.*":                        "EXECUTE USER DEFINED FUNCTION APP.*",
		"EXECUTE FUNCTIONS app.*":                       "EXECUTE USER DEFINED FUNCTION APP.*",
		"EXECUTE USER FUNCTION app.*":                   "EXECUTE USER DEFINED FUNCTION APP.*",
		"EXECUTE BOOSTED FUNCTION app.fn":               "EXECUTE BOOSTED USER DEFINED FUNCTION APP.FN",
		"EXECUTE BOOSTED USER DEFINED FUNCTIONS app.fn": "EXECUTE BOOSTED USER DEFINED FUNCTION APP.FN",
		"EXECUTE PROCEDURES dbms.list*":                 "EXECUTE PROCEDURE DBMS.LIST*",
	} {
		if got := normalizePrivilegeAction(input); got != want {
			t.Errorf("normalizePrivilegeAction(%q) = %q, want %q", input, got, want)
		}
	}
	for _, test := range []struct {
		spelling, canonical string
	}{
		{"CREATE NEW NODE LABELS", "CREATE NEW LABEL"},
		{"CREATE NEW RELATIONSHIP TYPES", "CREATE NEW TYPE"},
		{"CREATE NEW PROPERTY NAMES", "CREATE NEW NAME"},
	} {
		server := &Server{
			users:          map[string]User{"admin": {Roles: []string{"admin"}}},
			rolePrivileges: map[string][]Privilege{"schema_writer": {}},
		}
		admin := &connState{principal: "admin", roles: []string{"admin"}}
		query := "GRANT " + test.spelling + " ON DATABASE gql TO schema_writer"
		if _, handled, err := server.executeAdminQueryWithParams(admin, query, nil); err != nil || !handled {
			t.Fatalf("%s was not accepted: handled=%v err=%v", query, handled, err)
		}
		privileges := server.rolePrivileges["schema_writer"]
		if len(privileges) != 1 || privileges[0].Action != test.canonical || !privilegeActionCovers("NAME MANAGEMENT", privileges[0].Action) {
			t.Fatalf("GRANT %s stored privilege %#v; expected canonical action %q covered by NAME MANAGEMENT", test.spelling, privileges, test.canonical)
		}
		granted, denied := server.rolePrivilegeFlagsFor([]string{"schema_writer"}, "gql", privilegeRequirement{Scope: "DATABASE", Action: test.canonical})
		if !granted || denied {
			t.Fatalf("GRANT %s was not enforced for its canonical action: granted=%v denied=%v", test.spelling, granted, denied)
		}
	}
	for input, want := range map[string]string{
		"node": "NODE", "nodes": "NODE", "relationship": "RELATIONSHIP", "elements": "ELEMENT", "invalid": "",
	} {
		if got := normalizePrivilegeEntity(input); got != want {
			t.Errorf("normalizePrivilegeEntity(%q) = %q, want %q", input, got, want)
		}
	}
	if !sameNameSet([]string{"Name", "Other"}, []string{"other", "name"}) || sameNameSet([]string{"Name"}, []string{"Other"}) || sameNameSet([]string{"Name"}, nil) {
		t.Fatal("sameNameSet failed set equality cases")
	}
	for _, tc := range []struct {
		privilege Privilege
		contains  string
	}{
		{Privilege{Effect: "GRANT", Action: "READ", Scope: "GRAPH", Graph: "gql", EntityKind: "NODE", Elements: []string{"Person"}}, "ON GRAPH gql NODE Person"},
		{Privilege{Effect: "GRANT", Action: "TRAVERSE", Scope: "GRAPH", Graph: "gql", EntityKind: "RELATIONSHIP", Elements: []string{"KNOWS"}}, "ON GRAPH gql RELATIONSHIP KNOWS"},
		{Privilege{Effect: "GRANT", Action: "TRAVERSE", Scope: "GRAPH", Graph: "gql", EntityKind: "ELEMENT", Elements: []string{"Person"}}, "ON GRAPH gql ELEMENT Person"},
		{Privilege{Effect: "GRANT", Action: "READ", Scope: "GRAPH", Graph: "gql", Properties: []string{"emailAddress"}}, "{emailAddress}"},
		{Privilege{Effect: "DENY", Action: "SHOW TRANSACTION", Scope: "DATABASE", Graph: "HOME", Users: []string{"Alice"}}, "ON HOME DATABASE"},
		{Privilege{Effect: "GRANT", Action: "SHOW USER", Scope: "DBMS"}, "ON DBMS"},
		{Privilege{Effect: "GRANT", Action: "TRAVERSE", Scope: "GRAPH", Graph: "HOME"}, "ON HOME GRAPH"},
		{Privilege{Effect: "GRANT", Action: "CREATE DATABASE", Scope: "DATABASE", Graph: "analytics"}, "ON DATABASE analytics"},
		{Privilege{Effect: "GRANT", Action: "READ", Scope: "GRAPH", Graph: "gql", EntityKind: "UNKNOWN"}, "ON GRAPH gql"},
	} {
		if rendered := privilegeCommand("reader", tc.privilege); !strings.Contains(rendered, tc.contains) {
			t.Errorf("privilegeCommand = %q, want substring %q", rendered, tc.contains)
		}
	}
	roundTrip := privilegeCommand("reader", Privilege{
		Effect: "GRANT", Action: "READ", Scope: "GRAPH", Graph: "gql",
		Properties: []string{"e`mail", "given name"}, Users: []string{"al`ice"},
	})
	for _, expected := range []string{"{`e``mail`, `given name`}", "(`al``ice`)"} {
		if !strings.Contains(roundTrip, expected) {
			t.Errorf("privilege command %q does not round-trip selector %q", roundTrip, expected)
		}
	}
	selectorText := strings.TrimPrefix(strings.SplitN(roundTrip, " ON GRAPH ", 2)[0], "GRANT ")
	action, properties, users := parsePrivilegeAction(selectorText)
	if action != "READ" || !reflect.DeepEqual(properties, []string{"e`mail", "given name"}) || !reflect.DeepEqual(users, []string{"al`ice"}) {
		t.Fatalf("render/parse privilege round trip = %q, %v, %v", action, properties, users)
	}
}

func TestQuotedPrivilegeSelectorsPersistAndEnforce(t *testing.T) {
	query := "GRANT TRAVERSE ON GRAPH `analytics, west` NODES `Person,Legal` TO `reader, team`"
	match := privilegeRE.FindStringSubmatch(query)
	if match == nil {
		t.Fatalf("quoted privilege selector did not match: %s", query)
	}
	server := &Server{
		users:          map[string]User{"root": {Roles: []string{"admin"}}},
		rolePrivileges: map[string][]Privilege{},
	}
	root := &connState{principal: "root", roles: []string{"admin"}}
	if _, handled, err := server.executeAdminQueryWithParams(root, "CREATE ROLE `reader, team`", nil); err != nil || !handled {
		t.Fatalf("create escaped role: handled=%v err=%v", handled, err)
	}
	if _, handled, err := server.executeAdminQueryWithParams(root, query, nil); err != nil || !handled {
		t.Fatalf("grant quoted selectors: handled=%v err=%v", handled, err)
	}
	privileges := server.rolePrivileges["reader, team"]
	if len(privileges) != 1 || privileges[0].Graph != "`analytics, west`" || !reflect.DeepEqual(privileges[0].Elements, []string{"Person,Legal"}) {
		t.Fatalf("stored quoted privilege = %#v", privileges)
	}
	required := privilegeRequirement{Scope: "GRAPH", Action: "TRAVERSE", EntityKind: "NODE", Element: "Person,Legal"}
	if granted, denied := server.rolePrivilegeFlagsForUser([]string{"reader, team"}, "alice", "analytics, west", required); !granted || denied {
		t.Fatalf("quoted graph/entity grant enforcement: granted=%v denied=%v", granted, denied)
	}
	revoke := strings.Replace(query, "GRANT", "REVOKE GRANT", 1)
	if _, handled, err := server.executeAdminQueryWithParams(root, revoke, nil); err != nil || !handled {
		t.Fatalf("revoke quoted selectors: handled=%v err=%v", handled, err)
	}
	if granted, denied := server.rolePrivilegeFlagsForUser([]string{"reader, team"}, "alice", "analytics, west", required); granted || denied {
		t.Fatalf("revoked quoted graph/entity grant still effective: granted=%v denied=%v; privileges=%#v", granted, denied, server.rolePrivileges["reader, team"])
	}
	for _, variant := range []string{
		"GRANT TRAVERSE ON HOME GRAPH NODES `Person,Legal` TO `reader, team`",
		"GRANT SHOW USER ON DBMS TO `reader, team`",
		"GRANT TRAVERSE ON GRAPH `analytics, west` FOR (n) WHERE n.active = true TO `reader, team`",
		"GRANT TRAVERSE ON GRAPH `analytics, west` FOR (n:`Person,Legal`) WHERE n.active = true TO `reader, team`",
		"GRANT TRAVERSE ON GRAPH `analytics, west` FOR ()-[r:KNOWS]->() WHERE r.active = true TO `reader, team`",
	} {
		if _, handled, err := server.executeAdminQueryWithParams(root, variant, nil); err != nil || !handled {
			t.Fatalf("escaped privilege variant %q: handled=%v err=%v", variant, handled, err)
		}
	}
	shown, handled, err := server.executeAdminQueryWithParams(root, "SHOW ROLE `reader, team` PRIVILEGES AS COMMANDS", nil)
	if err != nil || !handled || shown.RowCount() != 5 {
		t.Fatalf("SHOW privileges for escaped role: handled=%v err=%v", handled, err)
	}
	for _, row := range shown.Rows {
		command := row[0].(string)
		if !strings.Contains(command, "TO `reader, team`") {
			t.Fatalf("SHOW PRIVILEGES emitted invalid escaped role selector: %q", command)
		}
	}
	privileges = server.rolePrivileges["reader, team"]
	if len(privileges) != 5 {
		t.Fatalf("escaped HOME, DBMS and ABAC privileges stored = %#v", privileges)
	}
	foundHome, foundDBMS, foundABAC := false, false, false
	for _, privilege := range privileges {
		foundHome = foundHome || privilege.Graph == "HOME" && reflect.DeepEqual(privilege.Elements, []string{"Person,Legal"})
		foundDBMS = foundDBMS || privilege.Scope == "DBMS" && privilege.Action == "SHOW USER"
		foundABAC = foundABAC || privilege.Predicate != "" || privilege.PathPattern != ""
	}
	if !foundHome || !foundDBMS || !foundABAC {
		t.Fatalf("escaped privilege variants lost selector metadata: %#v", privileges)
	}
}

func TestPartiallyQuotedPrivilegeGlobsAreParsedAndEnforced(t *testing.T) {
	server := &Server{
		users:          map[string]User{"root": {Roles: []string{"admin"}}},
		rolePrivileges: map[string][]Privilege{},
	}
	root := &connState{principal: "root", roles: []string{"admin"}}
	if _, handled, err := server.executeAdminQueryWithParams(root, "CREATE ROLE scoped", nil); err != nil || !handled {
		t.Fatalf("create role: handled=%v err=%v", handled, err)
	}
	for _, query := range []string{
		"GRANT EXECUTE PROCEDURE mine.public.`with#*§Characters` ON DBMS TO scoped",
		"GRANT EXECUTE PROCEDURE mine.private.`with#Spec???§Characters` ON DBMS TO scoped",
		"GRANT EXECUTE PROCEDURE `mine.public.with#*§Characters` ON DBMS TO scoped",
	} {
		if _, handled, err := server.executeAdminQueryWithParams(root, query, nil); err != nil || !handled {
			t.Fatalf("grant partially quoted glob %q: handled=%v err=%v", query, handled, err)
		}
	}
	for _, name := range []string{
		"mine.public.with#Special§Characters",
		"mine.private.with#Special§Characters",
	} {
		requirement := privilegeRequirement{Scope: "DBMS", Action: "EXECUTE PROCEDURE " + name}
		if granted, denied := server.rolePrivilegeFlagsFor([]string{"scoped"}, "", requirement); !granted || denied {
			t.Errorf("partially quoted glob did not grant %s: granted=%v denied=%v", name, granted, denied)
		}
	}
	if _, handled, err := server.executeAdminQueryWithParams(root, "DENY EXECUTE PROCEDURE mine.public.`with#Special?Characters` ON DBMS TO scoped", nil); err != nil || !handled {
		t.Fatalf("deny partially quoted glob: handled=%v err=%v", handled, err)
	}
	requirement := privilegeRequirement{Scope: "DBMS", Action: "EXECUTE PROCEDURE mine.public.with#Special§Characters"}
	if granted, denied := server.rolePrivilegeFlagsFor([]string{"scoped"}, "", requirement); !granted || !denied {
		t.Fatalf("quoted wildcard DENY should coexist with GRANT and override it: granted=%v denied=%v", granted, denied)
	}
}

func TestShowPrivilegesShapesAndRoleFilters(t *testing.T) {
	s := &Server{rolePrivileges: map[string][]Privilege{
		"reader": {
			{Effect: "GRANT", Action: "READ", Scope: "GRAPH", Graph: "gql"},
			{Effect: "DENY", Action: "TRAVERSE", Scope: "GRAPH", Graph: "zeta"},
			{Effect: "GRANT", Action: "READ", Scope: "DATABASE", Graph: "analytics"},
			{Effect: "GRANT", Action: "READ", Scope: "GRAPH", Graph: "alpha"},
		},
		"writer": {{Effect: "DENY", Action: "CREATE", Scope: "GRAPH", Graph: "gql"}},
		"empty":  {},
	}}
	all := s.showPrivileges("", false)
	if len(all.Columns) != 14 || len(all.Rows) != 58 {
		t.Fatalf("SHOW PRIVILEGES rows/columns = %d/%d", len(all.Rows), len(all.Columns))
	}
	filtered := s.showPrivileges("reader", false)
	if len(filtered.Rows) != 9 || filtered.Rows[0][0] != "reader" {
		t.Fatalf("role-filtered privileges = %#v", filtered.Rows)
	}
	commands := s.showPrivileges("", true)
	if len(commands.Columns) != 1 || len(commands.Rows) != 58 {
		t.Fatalf("privilege commands = %#v", commands)
	}
	empty := s.showPrivileges("missing", true)
	if len(empty.Rows) != 0 {
		t.Fatalf("unknown role commands = %#v", empty.Rows)
	}
}

func TestNeo4jPrivilegeViewMapsDeniedPropertySubgraphAndMissingUser(t *testing.T) {
	if neo4jPrivilegeView(nil, false) != nil {
		t.Fatal("nil privilege source should remain nil")
	}
	source := &cypher.Result{
		Columns: []string{"role", "action", "scope", "graph", "entityKind", "elements", "properties", "users", "effect", "predicate", "patternProperties", "pathPattern", "immutable"},
		Rows:    [][]any{{"public", "READ", "GRAPH", "gql", "NODE", []string{"Person"}, []string{"name"}, []string{"alice"}, "DENY", "n.active = true", "{active: true}", "(n:Person)", true}},
	}
	result := neo4jPrivilegeView(source, true)
	if len(result.Columns) != 8 || len(result.Rows) != 1 {
		t.Fatalf("mapped privilege view = %#v", result)
	}
	want := []any{"DENIED", "match", "subgraph", "gql", "PATTERN((n:Person))", "PUBLIC", true, nil}
	if !reflect.DeepEqual(result.Rows[0], want) {
		t.Fatalf("mapped privilege row = %#v, want %#v", result.Rows[0], want)
	}
}

func TestShowSupportedPrivilegesAndProjection(t *testing.T) {
	s := &Server{}
	result, handled, err := s.executeAdminQuery("SHOW SUPPORTED PRIVILEGES")
	if err != nil || !handled {
		t.Fatalf("SHOW SUPPORTED PRIVILEGES: handled=%v err=%v", handled, err)
	}
	wantColumns := []string{"action", "qualifier", "target", "scope", "description"}
	if !reflect.DeepEqual(result.Columns, wantColumns) || len(result.Rows) == 0 {
		t.Fatalf("supported privilege shape = %#v rows=%d", result.Columns, len(result.Rows))
	}
	var hasGraphSelector, hasTransactionQualifier, hasDatabaseManagementScope, hasCompositeManagementScope bool
	var hasMetadataQualifierShape bool
	labelQualifiers := map[string]bool{"set label": false, "remove label": false}
	listedActions := map[string]bool{}
	descriptions := map[string]string{}
	databaseNamePrivileges := map[string]bool{
		"create new label": false, "create new type": false,
		"create new name": false, "create new property name": false,
	}
	databaseManagementPrivileges := map[string]bool{
		"alter database": false, "set database access": false,
		"set database default language": false, "alter composite database": false,
	}
	for _, row := range result.Rows {
		if len(row) != len(wantColumns) {
			t.Fatalf("supported privilege row = %#v", row)
		}
		action := row[0].(string)
		description, ok := row[4].(string)
		if !ok || strings.TrimSpace(description) == "" || description == "Allows "+action+" operations." {
			t.Errorf("SHOW SUPPORTED PRIVILEGES has no action-specific description for %q: %v", action, row[4])
		}
		if row[0] == "traverse" && row[2] == "graph" {
			scopes, ok := row[3].([]any)
			hasGraphSelector = ok && reflect.DeepEqual(scopes, []any{"elements", "nodes", "pattern", "relationships"})
		}
		if row[0] == "show transaction" && row[1] == "username" && row[2] == "database" {
			hasTransactionQualifier = true
		}
		if row[0] == "database management" && row[2] == "dbms" && row[3] == nil {
			hasDatabaseManagementScope = true
		}
		if row[0] == "composite database management" && row[2] == "dbms" && row[3] == nil {
			hasCompositeManagementScope = true
		}
		if row[0] == "show user metadata" && row[1] == nil && row[2] == "dbms" && row[3] == nil {
			hasMetadataQualifierShape = true
		}
		if action, ok := row[0].(string); ok {
			if _, expectedDatabaseManagementPrivilege := databaseManagementPrivileges[action]; expectedDatabaseManagementPrivilege {
				if row[1] == nil && row[2] == "database" && row[3] == nil {
					databaseManagementPrivileges[action] = true
				}
			}
			if _, isLabelAction := labelQualifiers[action]; isLabelAction {
				if row[1] != "label" || row[2] != "graph" || row[3] != nil {
					t.Errorf("SHOW SUPPORTED PRIVILEGES row for %q has wrong qualifier/target/scope: %#v", action, row)
				} else {
					labelQualifiers[action] = true
				}
			}
			if _, expectedDatabasePrivilege := databaseNamePrivileges[action]; expectedDatabasePrivilege {
				if row[1] != nil || row[2] != "database" || row[3] != nil {
					t.Errorf("SHOW SUPPORTED PRIVILEGES row for %q has wrong target/qualifier/scope: %#v", action, row)
				} else {
					databaseNamePrivileges[action] = true
				}
			}
		}
		listedActions[action] = true
		descriptions[action] = description
	}
	if !hasGraphSelector || !hasTransactionQualifier || !hasDatabaseManagementScope || !hasCompositeManagementScope || !hasMetadataQualifierShape {
		t.Fatalf("supported privilege selectors missing: traverse=%v transaction=%v databaseManagement=%v compositeDatabaseManagement=%v metadata=%v", hasGraphSelector, hasTransactionQualifier, hasDatabaseManagementScope, hasCompositeManagementScope, hasMetadataQualifierShape)
	}
	for action, seen := range databaseNamePrivileges {
		if !seen {
			t.Errorf("SHOW SUPPORTED PRIVILEGES omitted database-scoped name action %q", action)
		}
	}
	for action, seen := range databaseManagementPrivileges {
		if !seen {
			t.Errorf("SHOW SUPPORTED PRIVILEGES omitted database-scoped management action %q", action)
		}
	}
	for action, seen := range labelQualifiers {
		if !seen {
			t.Errorf("SHOW SUPPORTED PRIVILEGES omitted the label qualifier for %q", action)
		}
	}
	for _, action := range []string{
		"create new label", "create new type", "create new property name", "create new name",
		"create auth rule", "alter auth rule", "drop auth rule", "rename auth rule", "show auth rule",
		"auth rule management", "impersonate", "set user metadata", "show user metadata", "user metadata management", "composite database management", "alias management", "show database",
	} {
		if !listedActions[action] {
			t.Errorf("SHOW SUPPORTED PRIVILEGES omitted executable action %q", action)
		}
	}
	for action, want := range map[string]string{
		"all database privileges": "allows access, index, constraint, and name management for the specified database or remote database alias",
		"show transaction":        "Allows listing transactions for the selected users in the selected database.",
		"server management":       "enables the specified roles to show, enable, rename, alter, reallocate, deallocate, and drop servers",
		"alias management":        "enables the specified roles to list, create, delete, and modify aliases",
		"set database access":     "enables the specified roles to modify access to standard databases",
		"read":                    "enables the specified properties of the found entities to be read",
	} {
		if got := descriptions[action]; got != want {
			t.Errorf("SHOW SUPPORTED PRIVILEGES description for %q = %q, want %q", action, got, want)
		}
	}
	for key, want := range neo4j526PrivilegeDescriptions {
		parts := strings.Split(key, "\x00")
		found := false
		for _, row := range result.Rows {
			qualifier := ""
			if row[1] != nil {
				qualifier = row[1].(string)
			}
			if row[0] == parts[0] && qualifier == parts[1] && row[2] == parts[2] {
				found = true
				if row[4] != want {
					t.Errorf("Neo4j 5.26 privilege description %q = %q, want %q", key, row[4], want)
				}
			}
		}
		if !found {
			t.Errorf("Neo4j 5.26 core privilege row %q is absent", key)
		}
	}
	projected, handled, err := s.executeAdminQuery("SHOW SUPPORTED PRIVILEGES YIELD action, target ORDER BY action LIMIT 1 RETURN action AS privilege")
	if err != nil || !handled || !reflect.DeepEqual(projected.Columns, []string{"privilege"}) || projected.RowCount() != 1 {
		t.Fatalf("supported privilege YIELD pipeline = %#v handled=%v err=%v", projected, handled, err)
	}
	filtered, handled, err := s.executeAdminQuery("SHOW SUPPORTED PRIVILEGES WHERE target = 'dbms'")
	if err != nil || !handled || filtered.RowCount() == 0 {
		t.Fatalf("supported privilege WHERE pipeline = %#v handled=%v err=%v", filtered, handled, err)
	}
	for _, row := range filtered.Rows {
		if row[2] != "dbms" {
			t.Errorf("supported privilege WHERE returned non-DBMS row: %#v", row)
		}
	}
	filteredOut, handled, err := s.executeAdminQuery("SHOW SUPPORTED PRIVILEGES WHERE target = 'missing'")
	if err != nil || !handled || filteredOut.RowCount() != 0 {
		t.Fatalf("nonmatching supported privilege WHERE = %#v handled=%v err=%v", filteredOut, handled, err)
	}
	page, handled, err := s.executeAdminQuery("SHOW SUPPORTED PRIVILEGES YIELD action, target RETURN action AS privilege ORDER BY privilege DESC SKIP 2 LIMIT 3")
	if err != nil || !handled || page.RowCount() != 3 || !reflect.DeepEqual(page.Columns, []string{"privilege"}) {
		t.Fatalf("supported privilege RETURN pagination = %#v handled=%v err=%v", page, handled, err)
	}
	aggregated, handled, err := s.executeAdminQuery("SHOW SUPPORTED PRIVILEGES YIELD action RETURN count(action) AS total")
	if err != nil || !handled || !reflect.DeepEqual(aggregated.Columns, []string{"total"}) || !reflect.DeepEqual(aggregated.Rows, [][]any{{int64(len(result.Rows))}}) {
		t.Fatalf("supported privilege RETURN aggregation = %#v handled=%v err=%v; want count %d", aggregated, handled, err, len(result.Rows))
	}
	distinctTargets, handled, err := s.executeAdminQuery("SHOW SUPPORTED PRIVILEGES YIELD target RETURN DISTINCT target ORDER BY target")
	if err != nil || !handled || !reflect.DeepEqual(distinctTargets.Columns, []string{"target"}) || distinctTargets.RowCount() < 3 {
		t.Fatalf("supported privilege DISTINCT RETURN = %#v handled=%v err=%v", distinctTargets, handled, err)
	}
	secured := &Server{
		users:          map[string]User{"alice": {Roles: []string{"viewer"}}},
		rolePrivileges: map[string][]Privilege{"viewer": {}},
	}
	requester := &connState{principal: "alice", roles: []string{"viewer"}, database: "gql"}
	if err := secured.authorizeQuery(requester, "SHOW SUPPORTED PRIVILEGES WHERE target = 'dbms'"); err == nil {
		t.Fatal("SHOW SUPPORTED PRIVILEGES bypassed SHOW PRIVILEGE authorization")
	}
	secured.rolePrivileges["viewer"] = append(secured.rolePrivileges["viewer"], Privilege{Effect: "GRANT", Scope: "DBMS", Action: "SHOW PRIVILEGE"})
	if err := secured.authorizeQuery(requester, "SHOW SUPPORTED PRIVILEGES WHERE target = 'dbms'"); err != nil {
		t.Fatalf("SHOW PRIVILEGE grant did not authorize supported privilege listing: %v", err)
	}
}

func TestShowSupportedPrivilegesMatchesNeo4j526CoreMatrix(t *testing.T) {
	server := &Server{}
	result, handled, err := server.executeAdminQuery("SHOW SUPPORTED PRIVILEGES")
	if err != nil || !handled {
		t.Fatalf("SHOW SUPPORTED PRIVILEGES handled=%v err=%v", handled, err)
	}
	type privilegeRow struct {
		action, qualifier, target string
		scope                     []any
	}
	var graphElements = []any{"elements", "nodes", "relationships"}
	var graphPattern = []any{"elements", "nodes", "pattern", "relationships"}
	var graphWrite = []any{"elements", "nodes", "relationships"}
	expected := []privilegeRow{
		{"load", "", "all data", nil}, {"load", "", "cidr", nil},
		{"access", "", "database", nil}, {"all database privileges", "", "database", nil},
		{"constraint management", "", "database", nil}, {"create constraints", "", "database", nil},
		{"create indexes", "", "database", nil}, {"create new node labels", "", "database", nil},
		{"create new property names", "", "database", nil}, {"create new relationship types", "", "database", nil},
		{"drop constraints", "", "database", nil}, {"drop indexes", "", "database", nil},
		{"index management", "", "database", nil}, {"name management", "", "database", nil},
		{"show constraints", "", "database", nil}, {"show indexes", "", "database", nil},
		{"show transactions", "username", "database", nil}, {"start", "", "database", nil},
		{"stop", "", "database", nil}, {"terminate transactions", "username", "database", nil},
		{"transaction management", "username", "database", nil},
		{"alias management", "", "dbms", nil}, {"all dbms privileges", "", "dbms", nil},
		{"alter alias", "", "dbms", nil}, {"alter database", "", "dbms", nil},
		{"alter user", "", "dbms", nil}, {"assign privilege", "", "dbms", nil},
		{"assign role", "", "dbms", nil}, {"composite database management", "", "dbms", nil},
		{"create alias", "", "dbms", nil}, {"create composite database", "", "dbms", nil},
		{"create database", "", "dbms", nil}, {"create role", "", "dbms", nil},
		{"create user", "", "dbms", nil}, {"database management", "", "dbms", nil},
		{"drop alias", "", "dbms", nil}, {"drop composite database", "", "dbms", nil},
		{"drop database", "", "dbms", nil}, {"drop role", "", "dbms", nil},
		{"drop user", "", "dbms", nil}, {"execute admin procedures", "", "dbms", nil},
		{"execute boosted function", "function", "dbms", nil}, {"execute boosted procedure", "procedure", "dbms", nil},
		{"execute function", "function", "dbms", nil}, {"execute procedure", "procedure", "dbms", nil},
		{"impersonate", "username", "dbms", nil}, {"privilege management", "", "dbms", nil},
		{"remove privilege", "", "dbms", nil}, {"remove role", "", "dbms", nil},
		{"rename role", "", "dbms", nil}, {"rename user", "", "dbms", nil},
		{"role management", "", "dbms", nil}, {"server management", "", "dbms", nil},
		{"set auth", "", "dbms", nil}, {"set database access", "", "dbms", nil},
		{"set home database", "", "dbms", nil}, {"set password", "", "dbms", nil},
		{"set user status", "", "dbms", nil}, {"show alias", "", "dbms", nil},
		{"show privilege", "", "dbms", nil}, {"show role", "", "dbms", nil},
		{"show servers", "", "dbms", nil}, {"show settings", "setting", "dbms", nil},
		{"show user", "", "dbms", nil}, {"user management", "", "dbms", nil},
		{"all graph privileges", "", "graph", nil}, {"create", "", "graph", graphElements},
		{"delete", "", "graph", graphElements}, {"match", "property", "graph", graphPattern},
		{"merge", "property", "graph", graphWrite}, {"read", "property", "graph", graphPattern},
		{"remove label", "label", "graph", nil}, {"set label", "label", "graph", nil},
		{"set property", "property", "graph", graphWrite}, {"traverse", "", "graph", graphPattern},
		{"write", "", "graph", nil},
	}
	actual := make(map[string][]any, len(result.Rows))
	seenRows := make(map[string]bool, len(result.Rows))
	for _, row := range result.Rows {
		key := fmt.Sprintf("%s\x00%v\x00%s", row[0], row[1], row[2])
		fullRow := fmt.Sprintf("%#v", row)
		if seenRows[fullRow] {
			t.Errorf("SHOW SUPPORTED PRIVILEGES returned duplicate row: %#v", row)
		}
		seenRows[fullRow] = true
		if scopes, ok := row[3].([]any); ok {
			actual[key] = scopes
		} else {
			actual[key] = nil
		}
	}
	for _, want := range expected {
		key := fmt.Sprintf("%s\x00%v\x00%s", want.action, nullableString(want.qualifier), want.target)
		got, ok := actual[key]
		if !ok || !reflect.DeepEqual(got, want.scope) {
			t.Errorf("supported privilege %q qualifier=%q target=%q scope=%#v; got %#v present=%v", want.action, want.qualifier, want.target, want.scope, got, ok)
		}
	}
}

func TestShowDatabasePrivilegeIsAdvertisedAndEnforced(t *testing.T) {
	var catalogued bool
	for _, row := range showSupportedPrivileges().Rows {
		if row[0] == "show database" && row[1] == nil && row[2] == "dbms" && row[3] == nil {
			catalogued = true
		}
	}
	if !catalogued {
		t.Fatal("SHOW SUPPORTED PRIVILEGES omitted DBMS SHOW DATABASE")
	}

	requirement, ok := adminPrivilegeRequirement("SHOW DATABASES")
	want := privilegeRequirement{Scope: "DBMS", Action: "SHOW DATABASE"}
	if !ok || requirement.Scope != want.Scope || requirement.Action != want.Action {
		t.Fatalf("SHOW DATABASES requirement = %#v, %v; want %#v", requirement, ok, want)
	}

	server := &Server{
		users: map[string]User{"alice": {Roles: []string{"catalog_reader"}}},
		rolePrivileges: map[string][]Privilege{"catalog_reader": {{
			Effect: "GRANT", Scope: "DBMS", Action: "SHOW DATABASE",
		}}},
	}
	requester := &connState{principal: "alice", roles: []string{"catalog_reader"}}
	if err := server.authorizeQuery(requester, "SHOW DATABASES"); err != nil {
		t.Fatalf("catalogued SHOW DATABASE grant did not authorize SHOW DATABASES: %v", err)
	}
	server.rolePrivileges["catalog_reader"] = append(server.rolePrivileges["catalog_reader"], Privilege{
		Effect: "DENY", Scope: "DBMS", Action: "SHOW DATABASE",
	})
	if err := server.authorizeQuery(requester, "SHOW DATABASES"); err == nil {
		t.Fatal("SHOW DATABASES ignored a matching DBMS DENY")
	}
}

func TestAggregatePrivilegeDomainsCoverSupportedPrivilegeCatalog(t *testing.T) {
	result := showSupportedPrivileges()
	for _, row := range result.Rows {
		action := strings.ToUpper(row[0].(string))
		target := row[2].(string)
		switch action {
		case "EXECUTE PROCEDURE":
			action = "EXECUTE PROCEDURE dbms.listConfig"
		case "EXECUTE BOOSTED PROCEDURE":
			action = "EXECUTE BOOSTED PROCEDURE dbms.listConfig"
		case "EXECUTE FUNCTION":
			action = "EXECUTE USER DEFINED FUNCTION app.test"
		case "EXECUTE BOOSTED FUNCTION":
			action = "EXECUTE BOOSTED USER DEFINED FUNCTION app.test"
		default:
			action = normalizePrivilegeAction(action)
		}
		scope := map[string]string{
			"graph": "GRAPH", "database": "DATABASE", "dbms": "DBMS", "all data": "FILE", "cidr": "FILE",
		}[target]
		if scope == "" || !privilegeActionAllowedAtScope(action, scope) {
			t.Errorf("catalog action %q at target %q is not accepted at scope %q", action, target, scope)
		}
		switch target {
		case "dbms":
			if !isDBMSPrivilegeAction(action) {
				t.Errorf("DBMS catalog action %q is not covered by ALL DBMS PRIVILEGES", action)
			}
			if !privilegeActionCovers("ALL DBMS PRIVILEGES", action) {
				t.Errorf("ALL DBMS PRIVILEGES does not authorize catalog action %q", action)
			}
		case "graph":
			if action == "ALL GRAPH PRIVILEGES" {
				if !privilegeActionCovers(action, action) {
					t.Errorf("ALL GRAPH PRIVILEGES does not cover itself")
				}
			} else if !isGraphPrivilegeAction(action) {
				t.Errorf("graph catalog action %q is not covered by ALL GRAPH PRIVILEGES", action)
			}
		default:
			if isGraphPrivilegeAction(action) {
				t.Errorf("non-graph catalog action %q at target %q entered the ALL GRAPH PRIVILEGES domain", action, target)
			}
		}
	}
	if isDBMSPrivilegeAction("NOT A DBMS ACTION") {
		t.Fatal("unknown privilege action entered the DBMS aggregate domain")
	}
	if isGraphPrivilegeAction("NOT A GRAPH ACTION") {
		t.Fatal("unknown privilege action entered the graph aggregate domain")
	}
	for _, test := range []struct{ scope, action string }{
		{"GRAPH", "NOT A GRAPH ACTION"},
		{"FILE", "NOT A FILE ACTION"},
		{"DATABASE", "NOT A DATABASE ACTION"},
		{"DBMS", "NOT A DBMS ACTION"},
		{"UNKNOWN", "READ"},
	} {
		if privilegeActionAllowedAtScope(test.action, test.scope) {
			t.Errorf("unknown privilege %q was accepted at scope %q", test.action, test.scope)
		}
	}
}

func TestRolePrivilegeFlagsForUserExplicitPublicAndDefaultGraphScope(t *testing.T) {
	server := &Server{
		rolePrivileges: map[string][]Privilege{
			"public": {{Effect: "GRANT", Scope: "GRAPH", Graph: "gql", Action: "TRAVERSE"}},
		},
	}
	granted, denied := server.rolePrivilegeFlagsForUser(
		[]string{"PUBLIC"}, "", "gql",
		privilegeRequirement{Action: "TRAVERSE", Element: "Person", EntityKind: "NODE"},
	)
	if !granted || denied {
		t.Fatalf("explicit PUBLIC role with omitted scope = granted:%t denied:%t; want grant at default GRAPH scope", granted, denied)
	}

	server.rolePrivileges["public"] = []Privilege{{
		Effect: "DENY", Scope: "GRAPH", Graph: "gql", Action: "TRAVERSE",
	}}
	granted, denied = server.rolePrivilegeFlagsForUser(
		[]string{"public"}, "", "gql",
		privilegeRequirement{Action: "TRAVERSE", Element: "Person", EntityKind: "NODE"},
	)
	if granted || !denied {
		t.Fatalf("explicit PUBLIC deny with omitted scope = granted:%t denied:%t; want deny at default GRAPH scope", granted, denied)
	}
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func TestSupportedPrivilegeCatalogIsGrantableAtEveryDeclaredTarget(t *testing.T) {
	result := showSupportedPrivileges()
	validTargets := map[string]string{
		"graph": "ON GRAPH *", "database": "ON DATABASE *", "dbms": "ON DBMS",
		"all data": "ON ALL DATA", "cidr": "ON CIDR '192.0.2.0/24'",
	}
	for _, row := range result.Rows {
		if len(row) != 5 {
			t.Fatalf("supported privilege row has unexpected shape: %#v", row)
		}
		action, _ := row[0].(string)
		qualifier, _ := row[1].(string)
		target, _ := row[2].(string)
		targetClause, exists := validTargets[target]
		if !exists {
			t.Errorf("supported privilege %q advertises unknown target %q", action, target)
			continue
		}
		grantAction := strings.ToUpper(action)
		switch qualifier {
		case "property":
			grantAction += " {*}"
		case "secret":
			grantAction += " {*}"
		case "label":
			grantAction += " *"
		case "procedure", "function":
			grantAction += " *"
		case "username":
			grantAction += " (*)"
		case "setting":
			grantAction += " *"
		}
		for _, effect := range []string{"GRANT", "DENY"} {
			t.Run(effect+" "+action+" ON "+target, func(t *testing.T) {
				server := &Server{
					users:          map[string]User{"catalog_admin": {Roles: []string{"admin"}}},
					rolePrivileges: map[string][]Privilege{"catalog_test": {}},
				}
				requester := &connState{principal: "catalog_admin", roles: []string{"admin"}}
				query := fmt.Sprintf("%s %s %s TO catalog_test", effect, grantAction, targetClause)
				_, handled, err := server.executeAdminQueryFor(requester, query)
				if effect == "DENY" && strings.EqualFold(action, "merge") {
					if !handled || err == nil || len(server.rolePrivileges["catalog_test"]) != 0 {
						t.Fatalf("compound MERGE denial = handled:%v err:%v rules:%#v; want rejection without mutation", handled, err, server.rolePrivileges["catalog_test"])
					}
					return
				}
				if !handled || err != nil {
					t.Fatalf("advertised privilege is not actually assignable: %q handled=%v err=%v", query, handled, err)
				}
				if len(server.rolePrivileges["catalog_test"]) == 0 {
					t.Fatalf("%s did not persist an authorization rule for %q", effect, query)
				}
				revoke := fmt.Sprintf("REVOKE %s %s %s FROM catalog_test", effect, grantAction, targetClause)
				if _, handled, err := server.executeAdminQueryFor(requester, revoke); !handled || err != nil {
					t.Fatalf("advertised privilege is not actually revocable: %q handled=%v err=%v", revoke, handled, err)
				}
				if len(server.rolePrivileges["catalog_test"]) != 0 {
					t.Fatalf("%s did not remove the authorization rule for %q: %#v", effect, revoke, server.rolePrivileges["catalog_test"])
				}
			})
		}
		if declaredScopes, ok := row[3].([]any); ok {
			if target != "graph" {
				t.Errorf("non-graph privilege unexpectedly advertises entity scopes: %#v", row)
			}
			for _, declared := range declaredScopes {
				if declared != "elements" && declared != "nodes" && declared != "relationships" && declared != "pattern" {
					t.Errorf("privilege %q advertises unknown entity scope %v", action, declared)
				}
			}
		}
	}
}

func TestSupportedPrivilegeCatalogGrantAndDenyEffectsMatchDeclaredScopes(t *testing.T) {
	result := showSupportedPrivileges()
	for _, row := range result.Rows {
		action, _ := row[0].(string)
		qualifier, _ := row[1].(string)
		target, _ := row[2].(string)
		if target == "all data" || target == "cidr" {
			// FILE-scope LOAD is authorized by the LOAD CSV preflight path, not
			// rolePrivilegeFlagsForUser, which handles graph/database/DBMS rules.
			continue
		}
		requirement := privilegeRequirement{Action: normalizePrivilegeAction(action)}
		switch target {
		case "graph":
			requirement.Scope = "GRAPH"
			requirement.Element = "Person"
			requirement.EntityKind = "NODE"
			switch qualifier {
			case "property":
				requirement.Property = "name"
			}
		case "database":
			requirement.Scope = "DATABASE"
		case "dbms":
			requirement.Scope = "DBMS"
		default:
			t.Errorf("supported privilege %q has unhandled target %q", action, target)
			continue
		}
		switch qualifier {
		case "procedure":
			requirement.Action = "EXECUTE PROCEDURE app.catalogProbe"
		case "function":
			requirement.Action = "EXECUTE USER DEFINED FUNCTION app.catalogProbe"
		case "boosted procedure":
			requirement.Action = "EXECUTE BOOSTED PROCEDURE app.catalogProbe"
		case "boosted function":
			requirement.Action = "EXECUTE BOOSTED USER DEFINED FUNCTION app.catalogProbe"
		}

		privilege := Privilege{
			Effect: "GRANT", Scope: requirement.Scope, Action: normalizePrivilegeAction(action), Graph: "gql",
		}
		if qualifier == "property" {
			privilege.Elements, privilege.Properties = []string{"*"}, []string{"*"}
		} else if qualifier == "label" {
			privilege.Elements = []string{"*"}
		} else if qualifier == "secret" {
			privilege.Properties = []string{"*"}
		}
		switch qualifier {
		case "procedure":
			privilege.Action = "EXECUTE PROCEDURE app.*"
		case "function":
			privilege.Action = "EXECUTE USER DEFINED FUNCTION app.*"
		case "boosted procedure":
			privilege.Action = "EXECUTE BOOSTED PROCEDURE app.*"
		case "boosted function":
			privilege.Action = "EXECUTE BOOSTED USER DEFINED FUNCTION app.*"
		}
		server := &Server{rolePrivileges: map[string][]Privilege{"catalog": {privilege}}}
		granted, denied := server.rolePrivilegeFlagsForUser([]string{"catalog"}, "", "gql", requirement)
		if !granted || denied {
			t.Errorf("catalog GRANT %q ON %s did not authorize its declared requirement %#v: granted=%t denied=%t", action, target, requirement, granted, denied)
		}
		privilege.Effect = "DENY"
		server.rolePrivileges["catalog"] = []Privilege{privilege}
		granted, denied = server.rolePrivilegeFlagsForUser([]string{"catalog"}, "", "gql", requirement)
		if !denied {
			t.Errorf("catalog DENY %q ON %s did not deny its declared requirement %#v: granted=%t denied=%t", action, target, requirement, granted, denied)
		}
	}
}

func TestSupportedGraphPrivilegeEntityScopesCoverDeclaredResources(t *testing.T) {
	for _, row := range showSupportedPrivileges().Rows {
		if row[2] != "graph" {
			continue
		}
		action := normalizePrivilegeAction(row[0].(string))
		qualifier, _ := row[1].(string)
		scopes, _ := row[3].([]any)
		for _, declared := range scopes {
			scope := declared.(string)
			var entityKinds []string
			selectorKind := "ELEMENT"
			switch scope {
			case "elements":
				entityKinds = []string{"NODE", "RELATIONSHIP"}
			case "nodes":
				entityKinds = []string{"NODE"}
				selectorKind = "NODE"
			case "relationships":
				entityKinds = []string{"RELATIONSHIP"}
				selectorKind = "RELATIONSHIP"
			case "pattern":
				// Path-selector execution and entity filtering are covered by
				// TestPrivilegePatternSelector* and the Bolt path-selector corpus.
				continue
			default:
				t.Fatalf("unknown graph privilege scope %q in %#v", scope, row)
			}
			for _, entityKind := range entityKinds {
				t.Run(fmt.Sprintf("%s/%s/%s", action, scope, entityKind), func(t *testing.T) {
					element := "Person"
					if entityKind == "RELATIONSHIP" {
						element = "KNOWS"
					}
					property := ""
					if qualifier == "property" {
						property = "name"
					}
					privilege := Privilege{
						Effect: "GRANT", Scope: "GRAPH", Graph: "gql", Action: action,
						EntityKind: selectorKind, Elements: []string{"*"},
					}
					if qualifier == "property" {
						privilege.Properties = []string{"*"}
					}
					server := &Server{rolePrivileges: map[string][]Privilege{"catalog": {privilege}}}
					requirement := privilegeRequirement{
						Scope: "GRAPH", Action: action, EntityKind: entityKind,
						Element: element, Property: property,
					}
					if granted, denied := server.rolePrivilegeFlagsForUser([]string{"catalog"}, "alice", "gql", requirement); !granted || denied {
						t.Fatalf("declared %s selector failed to grant %#v: granted=%v denied=%v", scope, requirement, granted, denied)
					}
					privilege.Effect = "DENY"
					server.rolePrivileges["catalog"] = []Privilege{privilege}
					if granted, denied := server.rolePrivilegeFlagsForUser([]string{"catalog"}, "alice", "gql", requirement); !denied {
						t.Fatalf("declared %s selector failed to deny %#v: granted=%v denied=%v", scope, requirement, granted, denied)
					}
					if selectorKind != "ELEMENT" {
						opposite := "NODE"
						if entityKind == "NODE" {
							opposite = "RELATIONSHIP"
						}
						wrongKind := requirement
						wrongKind.EntityKind = opposite
						if granted, denied := server.rolePrivilegeFlagsForUser([]string{"catalog"}, "alice", "gql", wrongKind); granted || denied {
							t.Fatalf("%s selector crossed into %s resource %#v: granted=%v denied=%v", scope, opposite, wrongKind, granted, denied)
						}
					}
				})
			}
		}
	}
}

func TestShowSettingsCatalogSelectorsProjectionAndAuthorization(t *testing.T) {
	server := &Server{}
	defaultResult, handled, err := server.executeAdminQuery("SHOW SETTINGS")
	if err != nil || !handled {
		t.Fatalf("SHOW SETTINGS: handled=%v err=%v", handled, err)
	}
	wantDefaults := []string{"name", "value", "isDynamic", "defaultValue", "description"}
	if !reflect.DeepEqual(defaultResult.Columns, wantDefaults) || defaultResult.RowCount() == 0 {
		t.Fatalf("SHOW SETTINGS shape/rows = %#v/%d", defaultResult.Columns, defaultResult.RowCount())
	}
	singular, handled, err := server.executeAdminQuery("SHOW SETTING")
	if err != nil || !handled || !reflect.DeepEqual(singular.Columns, wantDefaults) || singular.RowCount() != defaultResult.RowCount() {
		t.Fatalf("SHOW SETTING singular alias = %#v handled=%v err=%v", singular, handled, err)
	}
	all, handled, err := server.executeAdminQuery("SHOW SETTINGS YIELD *")
	if err != nil || !handled || len(all.Columns) != 9 || !reflect.DeepEqual(all.Columns[:5], wantDefaults) {
		t.Fatalf("SHOW SETTINGS YIELD * = %#v handled=%v err=%v", all, handled, err)
	}
	selected, handled, err := server.executeAdminQueryWithParams(nil,
		`SHOW SETTINGS $setting YIELD name, value`, cypher.Params{"setting": "db.checkpoint"})
	if err != nil || !handled || !reflect.DeepEqual(selected.Columns, []string{"name", "value"}) ||
		!reflect.DeepEqual(selected.Rows, [][]any{{"db.checkpoint", "PERIODIC"}}) {
		t.Fatalf("parameterized SHOW SETTINGS = %#v handled=%v err=%v", selected, handled, err)
	}
	selected, handled, err = server.executeAdminQueryWithParams(nil,
		`SHOW SETTINGS $settings YIELD name ORDER BY name`, cypher.Params{"settings": []any{"server.bolt.connection_keep_alive", "db.checkpoint"}})
	if err != nil || !handled || !reflect.DeepEqual(selected.Rows, [][]any{{"db.checkpoint"}, {"server.bolt.connection_keep_alive"}}) {
		t.Fatalf("list-selected SHOW SETTINGS = %#v handled=%v err=%v", selected, handled, err)
	}
	selected, handled, err = server.executeAdminQuery(`SHOW SETTINGS 'db.checkpoint', 'server.bolt.connection_keep_alive'`)
	if err != nil || !handled || selected.RowCount() != 2 {
		t.Fatalf("comma-selected SHOW SETTINGS = %#v handled=%v err=%v", selected, handled, err)
	}
	filtered, handled, err := server.executeAdminQuery(`SHOW SETTINGS YIELD name, value WHERE name STARTS WITH 'db.checkpoint' RETURN name ORDER BY name`)
	if err != nil || !handled || filtered.RowCount() != 6 || !reflect.DeepEqual(filtered.Columns, []string{"name"}) {
		t.Fatalf("filtered SHOW SETTINGS = %#v handled=%v err=%v", filtered, handled, err)
	}
	validated, handled, err := server.executeAdminQuery(`SHOW SETTINGS YIELD name, value WHERE name STARTS WITH 'db.checkpoint' CALL dbms.checkConfigValue(name, value) YIELD valid, message RETURN name, value, valid, message ORDER BY name`)
	if err != nil || !handled || validated.RowCount() != 6 || !reflect.DeepEqual(validated.Columns, []string{"name", "value", "valid", "message"}) {
		t.Fatalf("SHOW SETTINGS config-validation continuation = %#v handled=%v err=%v", validated, handled, err)
	}
	for _, row := range validated.Rows {
		if row[2] != true {
			t.Errorf("current setting failed config validation: %#v", row)
		}
	}
	emptyValidation, handled, err := server.executeAdminQuery(`SHOW SETTINGS YIELD name, value WHERE name = 'not-a-setting' CALL dbms.checkConfigValue(name, value) YIELD valid RETURN name, valid`)
	if err != nil || !handled || emptyValidation.RowCount() != 0 {
		t.Fatalf("empty SHOW SETTINGS validation input = %#v handled=%v err=%v", emptyValidation, handled, err)
	}
	missing, handled, err := server.executeAdminQuery(`SHOW SETTINGS 'db.setting.that.does.not.exist'`)
	if err != nil || !handled || missing.RowCount() != 0 {
		t.Fatalf("unknown SHOW SETTINGS selector = %#v handled=%v err=%v", missing, handled, err)
	}

	secured := &Server{
		users:          map[string]User{"alice": {Roles: []string{"viewer"}}},
		rolePrivileges: map[string][]Privilege{"viewer": {}},
	}
	requester := &connState{principal: "alice", roles: []string{"viewer"}, database: "gql"}
	if err := secured.authorizeQuery(requester, "SHOW SETTINGS"); err == nil {
		t.Fatal("SHOW SETTINGS bypassed SHOW SETTING authorization")
	}
	secured.rolePrivileges["viewer"] = append(secured.rolePrivileges["viewer"], Privilege{Effect: "GRANT", Scope: "DBMS", Action: "SHOW SETTING"})
	if err := secured.authorizeQuery(requester, "SHOW SETTINGS"); err != nil {
		t.Fatalf("SHOW SETTING grant did not authorize SHOW SETTINGS: %v", err)
	}
}

func TestImpersonatePrivilegeTargetsAndDenyOverride(t *testing.T) {
	server := &Server{rolePrivileges: map[string][]Privilege{
		"delegator": {
			{Effect: "GRANT", Scope: "DBMS", Action: "IMPERSONATE", Users: []string{"*"}},
			{Effect: "DENY", Scope: "DBMS", Action: "IMPERSONATE", Users: []string{"Blocked"}},
		},
	}}
	for _, test := range []struct {
		target  string
		granted bool
		denied  bool
	}{
		{target: "viewer", granted: true},
		{target: "blocked", granted: true, denied: true},
	} {
		granted, denied := server.rolePrivilegeFlagsForUser([]string{"delegator"}, "operator", "", privilegeRequirement{
			Scope: "DBMS", Action: "IMPERSONATE", Element: test.target,
		})
		if granted != test.granted || denied != test.denied {
			t.Errorf("IMPERSONATE %q flags = granted:%v denied:%v, want granted:%v denied:%v", test.target, granted, denied, test.granted, test.denied)
		}
	}
}

func TestPrivilegeActionHierarchy(t *testing.T) {
	cases := []struct {
		grant, required string
		want            bool
	}{
		{"ALL DBMS PRIVILEGES", "CREATE USER", true},
		{"ALL DBMS PRIVILEGES", "IMPERSONATE", true},
		{"ALL DBMS PRIVILEGES", "WRITE SECRETS", true},
		{"ALL DBMS PRIVILEGES", "EXECUTE BOOSTED PROCEDURE db.labels", true},
		{"ALL DBMS PRIVILEGES", "ALL DATABASE PRIVILEGES", false},
		{"ALL DBMS PRIVILEGES", "ALL GRAPH PRIVILEGES", false},
		{"ALL DBMS PRIVILEGES", "READ", false},
		{"ALL DBMS PRIVILEGES", "CREATE", false},
		{"ALL DBMS PRIVILEGES", "ACCESS", false},
		{"ALL DBMS PRIVILEGES", "START", false},
		{"ALL GRAPH PRIVILEGES", "READ", true},
		{"ALL GRAPH PRIVILEGES", "CREATE", true},
		{"ALL GRAPH PRIVILEGES", "REMOVE PROPERTY", true},
		{"ALL GRAPH PRIVILEGES", "CREATE USER", false},
		{"ALL GRAPH PRIVILEGES", "SHOW DATABASE", false},
		{"ALL GRAPH PRIVILEGES", "ACCESS", false},
		{"ALL GRAPH PRIVILEGES", "CREATE NEW LABEL", false},
		{"ALL GRAPH PRIVILEGES", "LOAD", false},
		{"ALL GRAPH PRIVILEGES", "ALL DBMS PRIVILEGES", false},
		{"ALL DATABASE PRIVILEGES", "ACCESS", true},
		{"ALL DATABASE PRIVILEGES", "START", false},
		{"ALL DATABASE PRIVILEGES", "STOP", false},
		{"ALL DATABASE PRIVILEGES", "CREATE INDEX", true},
		{"ALL DATABASE PRIVILEGES", "NAME MANAGEMENT", true},
		{"ALL DATABASE PRIVILEGES", "ALTER DATABASE", false},
		{"ALL DATABASE PRIVILEGES", "SET DATABASE ACCESS", false},
		{"ALL DATABASE PRIVILEGES", "SET DATABASE DEFAULT LANGUAGE", false},
		{"ALL DATABASE PRIVILEGES", "ALTER COMPOSITE DATABASE", false},
		{"ALL DATABASE PRIVILEGES", "TRANSACTION MANAGEMENT", false},
		{"ALL DATABASE PRIVILEGES", "CREATE DATABASE", false},
		{"ALL DATABASE PRIVILEGES", "DROP DATABASE", false},
		{"ALL DATABASE PRIVILEGES", "CREATE COMPOSITE DATABASE", false},
		{"ALL DATABASE PRIVILEGES", "DROP COMPOSITE DATABASE", false},
		{"ALL DATABASE PRIVILEGES", "CREATE ALIAS", false},
		{"ALL DATABASE PRIVILEGES", "CREATE USER", false},
		{"ALL DATABASE PRIVILEGES", "CREATE SERVER", false},
		{"TRANSACTION MANAGEMENT", "SHOW TRANSACTION", true},
		{"INDEX MANAGEMENT", "DROP INDEX", true},
		{"CONSTRAINT MANAGEMENT", "SHOW CONSTRAINT", true},
		{"NAME MANAGEMENT", "CREATE NEW PROPERTY NAME", true},
		{"NAME MANAGEMENT", "CREATE NEW LABEL", true},
		{"NAME MANAGEMENT", "CREATE NEW TYPE", true},
		{"CREATE NEW NAME", "CREATE NEW PROPERTY NAME", true},
		{"DATABASE MANAGEMENT", "CREATE ALIAS", false},
		{"DATABASE MANAGEMENT", "SHOW ALIAS", false},
		{"DATABASE MANAGEMENT", "START", false},
		{"DATABASE MANAGEMENT", "STOP", false},
		{"COMPOSITE DATABASE MANAGEMENT", "CREATE COMPOSITE DATABASE", true},
		{"COMPOSITE DATABASE MANAGEMENT", "DROP COMPOSITE DATABASE", true},
		{"COMPOSITE DATABASE MANAGEMENT", "ALTER COMPOSITE DATABASE", true},
		{"COMPOSITE DATABASE MANAGEMENT", "CREATE DATABASE", false},
		{"SERVER MANAGEMENT", "REALLOCATE DATABASE", true},
		{"SERVER MANAGEMENT", "SHOW SERVERS", true},
		{"SERVER MANAGEMENT", "CREATE SERVER", true},
		{"SERVER MANAGEMENT", "ENABLE SERVER", true},
		{"SERVER MANAGEMENT", "ALTER SERVER", true},
		{"SERVER MANAGEMENT", "RENAME SERVER", true},
		{"SERVER MANAGEMENT", "DROP SERVER", true},
		{"SERVER MANAGEMENT", "DEALLOCATE DATABASE", true},
		{"SHOW SERVER", "SHOW SERVERS", true},
		{"SHOW SERVERS", "SHOW SERVER", true},
		{"CREATE SERVER", "SERVER MANAGEMENT", false},
		{"USER MANAGEMENT", "IMPERSONATE", false},
		{"USER MANAGEMENT", "SHOW USER CREDENTIALS", true},
		{"USER MANAGEMENT", "SET USER STATUS", true},
		{"ALTER USER", "SET AUTH", true},
		{"AUTH RULE MANAGEMENT", "RENAME AUTH RULE", true},
		{"USER METADATA MANAGEMENT", "SHOW USER METADATA", true},
		{"SECRETS MANAGEMENT", "WRITE SECRETS", true},
		{"ALIAS MANAGEMENT", "CREATE ALIAS", true},
		{"ALIAS MANAGEMENT", "ALTER ALIAS", true},
		{"ALIAS MANAGEMENT", "DROP ALIAS", true},
		{"ALIAS MANAGEMENT", "SHOW ALIAS", true},
		{"ALIAS MANAGEMENT", "CREATE DATABASE", false},
		{"DATABASE MANAGEMENT", "CREATE ALIAS", false},
		{"ROLE MANAGEMENT", "ASSIGN ROLE", true},
		{"ROLE MANAGEMENT", "RENAME ROLE", true},
		{"PRIVILEGE MANAGEMENT", "REMOVE PRIVILEGE", true},
		{"WRITE", "SET PROPERTY", true},
		{"WRITE", "CREATE", true},
		{"WRITE", "DELETE", true},
		{"WRITE", "SET LABEL", true},
		{"WRITE", "REMOVE LABEL", true},
		{"WRITE", "SET AUTH", false},
		{"WRITE", "SET USER METADATA", false},
		{"WRITE", "REMOVE PRIVILEGE", false},
		{"SET PROPERTY", "REMOVE PROPERTY", true},
		{"MERGE", "MATCH", true},
		{"MERGE", "TRAVERSE", true},
		{"MERGE", "READ", true},
		{"MERGE", "CREATE", true},
		{"MERGE", "SET PROPERTY", true},
		{"MERGE", "DELETE", false},
		{"MERGE", "SET LABEL", false},
		{"MERGE", "REMOVE LABEL", false},
		{"MERGE", "REMOVE PROPERTY", true},
		{"MATCH", "TRAVERSE", true},
		{"READ", "TRAVERSE", false},
		{"EXECUTE USER DEFINED FUNCTION app.*", "EXECUTE USER DEFINED FUNCTION app.normalize", true},
		{"EXECUTE USER DEFINED FUNCTION app.normalize", "EXECUTE USER DEFINED FUNCTION app.other", false},
		{"EXECUTE PROCEDURE app.*", "EXECUTE PROCEDURE app.normalize", true},
		{"EXECUTE BOOSTED PROCEDURE app.*", "EXECUTE BOOSTED PROCEDURE app.normalize", true},
		{"EXECUTE BOOSTED USER DEFINED FUNCTION app.*", "EXECUTE BOOSTED USER DEFINED FUNCTION app.normalize", true},
	}
	for _, tc := range cases {
		t.Run(tc.grant+" grants "+tc.required, func(t *testing.T) {
			if got := privilegeActionCovers(tc.grant, tc.required); got != tc.want {
				t.Fatalf("privilegeActionCovers(%q, %q) = %v, want %v", tc.grant, tc.required, got, tc.want)
			}
		})
	}
}

func TestAggregatePrivilegesDoNotCrossSecurityDomains(t *testing.T) {
	database, err := db.OpenSingleFile(filepath.Join(t.TempDir(), "privileges.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.Query(`CREATE (:Existing {value: 1})`); err != nil {
		t.Fatal(err)
	}
	server := &Server{
		db: database,
		users: map[string]User{
			"admin": {Roles: []string{"dbms_only"}},
			"app":   {Roles: []string{"graph_only"}},
		},
		rolePrivileges: map[string][]Privilege{
			"dbms_only":  {{Effect: "GRANT", Scope: "DBMS", Action: "ALL DBMS PRIVILEGES"}},
			"graph_only": {{Effect: "GRANT", Scope: "GRAPH", Graph: "gql", Action: "ALL GRAPH PRIVILEGES"}},
		},
	}
	dbmsUser := &connState{principal: "admin", roles: []string{"dbms_only"}, database: "gql"}
	graphUser := &connState{principal: "app", roles: []string{"graph_only"}, database: "gql"}

	if err := server.authorizeQuery(dbmsUser, `SHOW DATABASES`); err != nil {
		t.Fatalf("ALL DBMS PRIVILEGES did not authorize SHOW DATABASES: %v", err)
	}
	for _, query := range []string{
		`MATCH (n:Existing) RETURN n.value`,
		`CREATE (:Existing)`,
		`START DATABASE gql`,
		`STOP DATABASE gql`,
	} {
		if err := server.authorizeQuery(dbmsUser, query); err == nil {
			t.Errorf("ALL DBMS PRIVILEGES authorized graph query %q", query)
		}
	}
	if err := server.authorizeQuery(graphUser, `MATCH (n:Existing) RETURN n.value`); err != nil {
		t.Fatalf("ALL GRAPH PRIVILEGES did not authorize graph read: %v", err)
	}
	for _, query := range []string{`SHOW DATABASES`, `START DATABASE gql`, `STOP DATABASE gql`} {
		if err := server.authorizeQuery(graphUser, query); err == nil {
			t.Errorf("ALL GRAPH PRIVILEGES authorized non-graph command %q", query)
		}
	}
}

func TestBoltAggregatePrivilegesStayWithinTheirDomains(t *testing.T) {
	database, err := db.OpenSingleFile(filepath.Join(t.TempDir(), "bolt-privileges.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.Query(`CREATE (:Existing {value: 1})`); err != nil {
		t.Fatal(err)
	}
	server := NewServerWithUsers(database, "gql", map[string]User{
		"dbms-only":  {Password: "secret", Roles: []string{"dbms_only"}},
		"graph-only": {Password: "secret", Roles: []string{"graph_only"}},
	})
	server.rolePrivileges["dbms_only"] = []Privilege{{Effect: "GRANT", Scope: "DBMS", Action: "ALL DBMS PRIVILEGES"}}
	server.rolePrivileges["graph_only"] = []Privilege{{Effect: "GRANT", Scope: "GRAPH", Graph: "gql", Action: "ALL GRAPH PRIVILEGES"}}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer listener.Close()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	openSession := func(username string) (neo4j.Driver, neo4j.Session) {
		t.Helper()
		driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth(username, "secret", ""))
		if err != nil {
			t.Fatalf("open %s Bolt driver: %v", username, err)
		}
		t.Cleanup(func() { _ = driver.Close() })
		if err := driver.VerifyConnectivity(); err != nil {
			t.Fatalf("verify %s Bolt driver: %v", username, err)
		}
		return driver, driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	}
	consume := func(session neo4j.Session, query string) error {
		t.Helper()
		result, err := session.Run(query, nil)
		if err == nil {
			_, err = result.Consume()
		}
		return err
	}
	_, dbmsSession := openSession("dbms-only")
	defer dbmsSession.Close()
	if err := consume(dbmsSession, `SHOW DATABASES`); err != nil {
		t.Fatalf("DBMS aggregate rejected SHOW DATABASES over Bolt: %v", err)
	}
	for _, query := range []string{`MATCH (n:Existing) RETURN n.value`, `CREATE (:Existing)`, `START DATABASE gql`, `STOP DATABASE gql`} {
		err := consume(dbmsSession, query)
		neoErr, ok := err.(*neo4j.Neo4jError)
		if !ok || neoErr.Code != "Neo.ClientError.Security.Forbidden" {
			t.Errorf("DBMS aggregate query %q error = %v, want Security.Forbidden", query, err)
		}
	}
	_, graphSession := openSession("graph-only")
	defer graphSession.Close()
	if err := consume(graphSession, `MATCH (n:Existing) RETURN n.value`); err != nil {
		t.Fatalf("graph aggregate rejected graph read over Bolt: %v", err)
	}
	for _, query := range []string{`SHOW DATABASES`, `START DATABASE gql`, `STOP DATABASE gql`} {
		err = consume(graphSession, query)
		neoErr, ok := err.(*neo4j.Neo4jError)
		if !ok || neoErr.Code != "Neo.ClientError.Security.Forbidden" {
			t.Errorf("graph aggregate query %q error = %v, want Security.Forbidden", query, err)
		}
	}
}

func TestAliasManagementPrivilegeScopeDistinguishesLocalAndRemote(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.CreateRemoteAlias("remote", "gql", "bolt+s://127.0.0.1:7687", "service", "secret"); err != nil {
		t.Fatal(err)
	}
	if err := manager.CreateAlias("local", "gql"); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, query  string
		remote       bool
		replace      bool
		replaceLocal bool
	}{
		{name: "create local", query: "CREATE ALIAS local FOR DATABASE gql"},
		{name: "create remote", query: "CREATE ALIAS another FOR DATABASE gql AT 'bolt+s://127.0.0.1:7687' USER service PASSWORD 'secret'", remote: true},
		{name: "replace local", query: "CREATE OR REPLACE ALIAS local FOR DATABASE gql", replace: true, replaceLocal: true},
		{name: "replace remote", query: "CREATE OR REPLACE ALIAS remote FOR DATABASE gql AT 'bolt+s://127.0.0.1:7687' USER service PASSWORD 'secret'", remote: true, replace: true},
		{name: "replace local with remote", query: "CREATE OR REPLACE ALIAS local FOR DATABASE gql AT 'bolt+s://127.0.0.1:7687' USER service PASSWORD 'secret'", remote: true, replace: true, replaceLocal: true},
		{name: "replace local with remote using OIDC", query: "CREATE OR REPLACE ALIAS local FOR DATABASE gql AT 'bolt+s://127.0.0.1:7687' OIDC CREDENTIAL FORWARDING", remote: true, replace: true, replaceLocal: true},
		{name: "alter local", query: "ALTER ALIAS local SET DATABASE TARGET gql"},
		{name: "alter remote", query: "ALTER ALIAS remote SET DATABASE TARGET gql", remote: true},
		{name: "drop local", query: "DROP ALIAS local"},
		{name: "drop remote", query: "DROP ALIAS remote", remote: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			requirement, ok := adminPrivilegeRequirement(test.query)
			if !ok {
				t.Fatalf("adminPrivilegeRequirement(%q) did not match", test.query)
			}
			selectedManager := (*db.Manager)(nil)
			if test.remote {
				selectedManager = manager
			}
			requirements := []privilegeRequirement{requirement}
			if test.replace {
				requirements = append(requirements, privilegeRequirement{Scope: "DBMS", Action: "DROP ALIAS", Element: "local"})
			}
			restrictLocalAliasManagementInheritance(requirements, test.query, selectedManager)
			server := &Server{
				manager: selectedManager,
				rolePrivileges: map[string][]Privilege{
					"database_manager": {{Effect: "GRANT", Scope: "DBMS", Action: "DATABASE MANAGEMENT"}},
					"alias_manager":    {{Effect: "GRANT", Scope: "DBMS", Action: "ALIAS MANAGEMENT"}},
				},
			}
			for _, req := range requirements {
				wantDatabaseManagement := test.remote && !(test.replace && test.replaceLocal && req.Action == "DROP ALIAS")
				if granted, denied := server.rolePrivilegeFlagsForUser([]string{"database_manager"}, "admin", "", req); granted != wantDatabaseManagement || denied {
					t.Errorf("DATABASE MANAGEMENT flags for %s = granted:%v denied:%v, want granted:%v denied:false", req.Action, granted, denied, wantDatabaseManagement)
				}
				if granted, denied := server.rolePrivilegeFlagsForUser([]string{"alias_manager"}, "admin", "", req); !granted || denied {
					t.Errorf("ALIAS MANAGEMENT flags for %s = granted:%v denied:%v, want granted:true denied:false", req.Action, granted, denied)
				}
			}
		})
	}
}

func TestAliasAuthorizationUsesAliasKindThroughAdminPath(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.CreateAlias("local", "gql"); err != nil {
		t.Fatal(err)
	}
	if err := manager.CreateRemoteAlias("remote", "gql", "bolt+s://127.0.0.1:7687", "service", "secret"); err != nil {
		t.Fatal(err)
	}
	server := &Server{
		manager: manager,
		users: map[string]User{
			"db_manager":             {Roles: []string{"db_manager"}},
			"alias_manager":          {Roles: []string{"alias_manager"}},
			"local_creator":          {Roles: []string{"local_creator"}},
			"db_manager_denied":      {Roles: []string{"db_manager", "deny_remote_create"}},
			"db_manager_drop_denied": {Roles: []string{"db_manager", "deny_remote_drop"}},
		},
		rolePrivileges: map[string][]Privilege{
			"db_manager":         {{Effect: "GRANT", Scope: "DBMS", Action: "DATABASE MANAGEMENT"}},
			"alias_manager":      {{Effect: "GRANT", Scope: "DBMS", Action: "ALIAS MANAGEMENT"}},
			"local_creator":      {{Effect: "GRANT", Scope: "DBMS", Action: "CREATE ALIAS"}},
			"deny_remote_create": {{Effect: "DENY", Scope: "DBMS", Action: "CREATE ALIAS"}},
			"deny_remote_drop":   {{Effect: "DENY", Scope: "DBMS", Action: "DROP ALIAS"}},
		},
	}
	cases := []struct {
		name, query, principal string
		wantAllowed            bool
	}{
		{name: "database management denied for local create", query: "CREATE ALIAS another FOR DATABASE gql", principal: "db_manager"},
		{name: "alias management permits local create", query: "CREATE ALIAS another FOR DATABASE gql", principal: "alias_manager", wantAllowed: true},
		{name: "specific grant permits local create", query: "CREATE ALIAS another FOR DATABASE gql", principal: "local_creator", wantAllowed: true},
		{name: "database management permits remote create", query: "CREATE ALIAS another FOR DATABASE gql AT 'bolt+s://127.0.0.1:7687' USER service PASSWORD 'secret'", principal: "db_manager", wantAllowed: true},
		{name: "explicit deny overrides remote create aggregate", query: "CREATE ALIAS another FOR DATABASE gql AT 'bolt+s://127.0.0.1:7687' USER service PASSWORD 'secret'", principal: "db_manager_denied"},
		{name: "database management denied for local alter", query: "ALTER ALIAS local SET DATABASE TARGET gql", principal: "db_manager"},
		{name: "database management permits remote alter", query: "ALTER ALIAS remote SET DATABASE TARGET gql", principal: "db_manager", wantAllowed: true},
		{name: "database management denied for local drop", query: "DROP ALIAS local", principal: "db_manager"},
		{name: "database management permits remote drop", query: "DROP ALIAS remote", principal: "db_manager", wantAllowed: true},
		{name: "explicit deny overrides remote drop aggregate", query: "DROP ALIAS remote", principal: "db_manager_drop_denied"},
		{name: "remote replacement of local requires alias management", query: "CREATE OR REPLACE ALIAS local FOR DATABASE gql AT 'bolt+s://127.0.0.1:7687' USER service PASSWORD 'secret'", principal: "db_manager"},
		{name: "remote replacement of remote accepts database management", query: "CREATE OR REPLACE ALIAS remote FOR DATABASE gql AT 'bolt+s://127.0.0.1:7687' USER service PASSWORD 'secret'", principal: "db_manager", wantAllowed: true},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			requester := &connState{principal: test.principal}
			err := server.authorizeQueryWithParams(requester, test.query, nil)
			if test.wantAllowed && err != nil {
				t.Fatalf("authorization rejected: %v", err)
			}
			if !test.wantAllowed && err == nil {
				t.Fatal("authorization unexpectedly succeeded")
			}
		})
	}
}

func TestSetPropertyPrivilegeCoversRemoveProperty(t *testing.T) {
	if !propertyActionCovers("SET PROPERTY", "REMOVE PROPERTY") {
		t.Fatal("SET PROPERTY must authorize REMOVE PROPERTY")
	}
	if propertyActionCovers("REMOVE PROPERTY", "SET PROPERTY") {
		t.Fatal("the local REMOVE PROPERTY extension must not authorize SET PROPERTY")
	}
	if propertyActionCovers("SET PROPERTY", "REMOVE LABEL") {
		t.Fatal("SET PROPERTY must not authorize label removal")
	}
}

func TestMergePrivilegeInheritanceAndDenyRejection(t *testing.T) {
	server := &Server{
		rolePrivileges: map[string][]Privilege{"merge_writer": {{
			Effect: "GRANT", Scope: "GRAPH", Graph: "gql", Action: "MERGE",
			EntityKind: "NODE", Elements: []string{"Person"}, Properties: []string{"name"},
		}}},
	}
	checks := []struct {
		requirement privilegeRequirement
		want        bool
	}{
		{privilegeRequirement{Scope: "GRAPH", Action: "TRAVERSE", EntityKind: "NODE", Element: "Person"}, true},
		{privilegeRequirement{Scope: "GRAPH", Action: "READ", EntityKind: "NODE", Element: "Person", Property: "name"}, true},
		{privilegeRequirement{Scope: "GRAPH", Action: "CREATE", EntityKind: "NODE", Element: "Person"}, true},
		{privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "name"}, true},
		{privilegeRequirement{Scope: "GRAPH", Action: "DELETE", EntityKind: "NODE", Element: "Person"}, false},
		{privilegeRequirement{Scope: "GRAPH", Action: "READ", EntityKind: "NODE", Element: "Person", Property: "email"}, false},
		{privilegeRequirement{Scope: "GRAPH", Action: "TRAVERSE", EntityKind: "NODE", Element: "Company"}, false},
	}
	for _, check := range checks {
		granted, denied := server.rolePrivilegeFlagsFor([]string{"merge_writer"}, "gql", check.requirement)
		if granted != check.want || denied {
			t.Errorf("MERGE privilege for %#v = granted:%v denied:%v; want granted:%v denied:false", check.requirement, granted, denied, check.want)
		}
	}
	query, err := cypher.Parse(`MERGE (n:Person {name: 'Ada'})`)
	if err != nil {
		t.Fatal(err)
	}
	requirements := queryPrivilegeRequirements(query, `MERGE (n:Person {name: 'Ada'})`, nil)
	wantRequirements := map[privilegeRequirement]bool{
		{Scope: "GRAPH", Action: "TRAVERSE", EntityKind: "NODE", Element: "Person"}:                       true,
		{Scope: "GRAPH", Action: "READ", EntityKind: "NODE", Element: "Person", Property: "name"}:         true,
		{Scope: "GRAPH", Action: "CREATE", EntityKind: "NODE", Element: "Person"}:                         true,
		{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: "NODE", Element: "Person", Property: "name"}: true,
	}
	for _, requirement := range requirements {
		delete(wantRequirements, requirement)
	}
	if len(wantRequirements) != 0 {
		t.Errorf("MERGE requirements missing component/property checks: %#v; got %#v", wantRequirements, requirements)
	}
	if _, handled, err := server.changePrivilege("DENY", "MERGE {*} ", "GRAPH", "gql", "", "", "merge_writer"); !handled || err == nil {
		t.Fatalf("DENY MERGE handled=%v err=%v; want explicit rejection", handled, err)
	}
}

func TestPrivilegeActionsRejectInvalidScopes(t *testing.T) {
	server := &Server{rolePrivileges: map[string][]Privilege{"reader": {}}}
	for _, test := range []struct {
		action, scope string
	}{
		{"ALL DATABASE PRIVILEGES", "DBMS"},
		{"ALL DBMS PRIVILEGES", "DATABASE"},
		{"ALL GRAPH PRIVILEGES", "DATABASE"},
		{"READ", "DBMS"},
		{"CREATE DATABASE", "DATABASE"},
		{"CREATE INDEX", "DBMS"},
		{"EXECUTE PROCEDURE dbms.listConfig", "DATABASE"},
		{"LOAD", "DBMS"},
	} {
		_, handled, err := server.changePrivilege("GRANT", test.action, test.scope, "gql", "", "", "reader")
		if !handled || err == nil {
			t.Errorf("GRANT %s ON %s handled=%v err=%v; want invalid-scope rejection", test.action, test.scope, handled, err)
		}
	}
	for _, test := range []struct {
		action, scope string
	}{
		{"ALL DATABASE PRIVILEGES", "DATABASE"},
		{"ALL DBMS PRIVILEGES", "DBMS"},
		{"ALL GRAPH PRIVILEGES", "GRAPH"},
		{"ALTER DATABASE", "DATABASE"},
		{"ALTER DATABASE", "DBMS"},
		{"EXECUTE PROCEDURE dbms.listConfig", "DBMS"},
	} {
		_, handled, err := server.changePrivilege("GRANT", test.action, test.scope, "gql", "", "", "reader")
		if !handled || err != nil {
			t.Errorf("GRANT %s ON %s handled=%v err=%v; want valid scope", test.action, test.scope, handled, err)
		}
	}
}

func TestGraphTypePrivilegeRequirements(t *testing.T) {
	for _, tc := range []struct {
		query               string
		needsNameManagement bool
		needsDropConstraint bool
		actions             []string
	}{
		{"ALTER CURRENT GRAPH TYPE SET {}", true, true, []string{"CREATE CONSTRAINT", "DROP CONSTRAINT", "NAME MANAGEMENT"}},
		{"ALTER CURRENT GRAPH TYPE SET {}", false, true, []string{"CREATE CONSTRAINT", "DROP CONSTRAINT"}},
		{"ALTER CURRENT GRAPH TYPE SET {}", false, false, []string{"CREATE CONSTRAINT"}},
		{"ALTER CURRENT GRAPH TYPE ADD {}", true, false, []string{"CREATE CONSTRAINT", "NAME MANAGEMENT"}},
		{"ALTER CURRENT GRAPH TYPE ADD {}", false, false, []string{"CREATE CONSTRAINT"}},
		{"ALTER CURRENT GRAPH TYPE ALTER {}", true, true, []string{"CREATE CONSTRAINT", "DROP CONSTRAINT", "NAME MANAGEMENT"}},
		{"ALTER CURRENT GRAPH TYPE ALTER {}", false, false, []string{"CREATE CONSTRAINT"}},
		{"ALTER CURRENT GRAPH TYPE DROP {}", true, false, []string{"DROP CONSTRAINT"}},
	} {
		t.Run(tc.query+"/name-management", func(t *testing.T) {
			got := graphTypeAdminPrivilegeRequirements(tc.query, tc.needsNameManagement, tc.needsDropConstraint)
			if len(got) != len(tc.actions) {
				t.Fatalf("requirements = %#v, want actions %v", got, tc.actions)
			}
			for i, action := range tc.actions {
				if got[i].Scope != "DATABASE" || got[i].Action != action {
					t.Fatalf("requirement[%d] = %#v, want DATABASE/%s", i, got[i], action)
				}
			}
		})
	}
}

func TestGraphTypeAuthorizationRequiresNameManagementOnlyForNewTokens(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.Query(`CREATE (:Person {name: 'Ada'})-[:KNOWS {since: 2020}]->(:Person {name: 'Grace'})`); err != nil {
		t.Fatal(err)
	}
	server := &Server{
		db:    database,
		users: map[string]User{"alice": {Roles: []string{"schema_operator"}}},
		rolePrivileges: map[string][]Privilege{"schema_operator": {
			{Effect: "GRANT", Scope: "DATABASE", Graph: "gql", Action: "CREATE CONSTRAINT"},
			{Effect: "GRANT", Scope: "DATABASE", Graph: "gql", Action: "DROP CONSTRAINT"},
		}},
	}
	connection := &connState{principal: "alice", roles: []string{"schema_operator"}, database: "gql"}
	existingTokens := `ALTER CURRENT GRAPH TYPE SET { (:Person => {name :: STRING}), (:Person)-[:KNOWS => {since :: INTEGER}]->(:Person) }`
	if err := server.authorizeQuery(connection, existingTokens); err != nil {
		t.Fatalf("known-token graph type required NAME MANAGEMENT: %v", err)
	}
	newToken := `ALTER CURRENT GRAPH TYPE SET { (:Person => :Employee {name :: STRING}) }`
	if err := server.authorizeQuery(connection, newToken); err == nil || !strings.Contains(err.Error(), "NAME MANAGEMENT") {
		t.Fatalf("graph type introducing a label without NAME MANAGEMENT error = %v", err)
	}
	server.rolePrivileges["schema_operator"] = append(server.rolePrivileges["schema_operator"], Privilege{
		Effect: "GRANT", Scope: "DATABASE", Graph: "gql", Action: "NAME MANAGEMENT",
	})
	if err := server.authorizeQuery(connection, newToken); err != nil {
		t.Fatalf("NAME MANAGEMENT grant did not authorize the new graph-type label: %v", err)
	}
}

func TestRemovedPropertyNeedsItsPrivilege(t *testing.T) {
	for text, property := range map[string]string{
		"MATCH (n:A) REMOVE n.secret":      "secret",
		"MATCH (n:A) REMOVE n['secret']":   "secret",
		"MATCH (n:A) REMOVE n[$key]":       "secret",
		"MATCH (n:A) REMOVE (n)['secret']": "secret",
		"MATCH (n:A) REMOVE n[n.name]":     "*",
	} {
		query, err := cypher.Parse(text)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, requirement := range queryPrivilegeRequirements(query, text, cypher.Params{"key": "secret"}) {
			if requirement.Action == "REMOVE PROPERTY" {
				got = append(got, requirement.Property)
			}
		}
		if len(got) != 1 || got[0] != property {
			t.Errorf("%s: needs REMOVE PROPERTY for %q, want %q", text, got, property)
		}
	}
	text := "MATCH (n:A) REMOVE n[n.name]"
	query, err := cypher.Parse(text)
	if err != nil {
		t.Fatal(err)
	}
	reads := false
	for _, requirement := range queryPrivilegeRequirements(query, text, nil) {
		reads = reads || requirement.Action == "READ" && requirement.Property == "name"
	}
	if !reads {
		t.Error("the property that gives the name is read without a privilege")
	}
}
