package boltserver

import (
	"maps"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// countedCancellation counts how often a running query asks whether to stop.
type countedCancellation struct{ asked int }

func (c *countedCancellation) IsCancelled() bool { c.asked++; return false }

// The check of the privileges does not run the query: the executor checks each
// element when it writes it.
func TestAuthorizationRunsNoQuery(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	runQueryOn(t, database, "CREATE (:A {x: 1})-[:T]->(:B)")
	server := NewServerWithUsers(database, "test", map[string]User{"bob": {Roles: []string{"publisher", "careful"}}})
	server.rolePrivileges = map[string][]Privilege{"careful": {{Effect: "DENY", Action: "CREATE", Scope: "GRAPH", Graph: "*", EntityKind: "NODE", Elements: []string{"Secret"}}}}
	bob := &connState{database: "neo4j", principal: "bob", roles: server.users["bob"].Roles}
	for _, query := range []string{
		"CREATE (:A)-[:T]->(:B)", "WITH 'A' AS name CREATE (:$(name))", "WITH 'T' AS name CREATE (:A)-[:$(name)]->(:B)",
		"MATCH (n:A) WITH n, 'B' AS name SET n:$(name)", "MATCH (n:A) WITH n, {x: 1} AS map SET n += map",
	} {
		cancellation := &countedCancellation{}
		if err := server.authorizeQueryWithParams(bob, query, cypher.Params{"__gql.cancel": cancellation}); err != nil || cancellation.asked != 0 {
			t.Errorf("%s: %v, asked %d times whether to stop", query, err, cancellation.asked)
		}
	}
	if err := tryWrite(server, bob, "WITH 'Secret' AS name CREATE (:$(name))", nil); err == nil {
		t.Error("a denied label was accepted")
	}
}

// tryWrite checks the privileges for a query and, if it writes, runs it on a
// copy of the graph.
func tryWrite(server *Server, cs *connState, query string, params cypher.Params) error {
	own := cypher.Params{}
	maps.Copy(own, params)
	if err := server.authorizeQueryWithParams(cs, query, own); err != nil {
		return err
	}
	parsed, err := cypher.Parse(query)
	if err != nil || !cypher.HasWrite(parsed) {
		return err
	}
	database, err := server.selectedDB(cs)
	if err != nil {
		return err
	}
	_, err = cypher.ExecParams(graph.Clone(database.GraphSnapshot()), parsed, own)
	return err
}

func runQueryOn(t *testing.T, database *db.DB, query string) {
	t.Helper()
	if _, err := database.Query(query); err != nil {
		t.Fatal(err)
	}
}

// A filter runs at each read of a property, so users that read everything must
// not have one.
func TestOnlyRestrictedUsersHavePropertyFilter(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server := NewServerWithUsers(database, "test", nil)
	deny := Privilege{Effect: "DENY", Action: "READ", Scope: "GRAPH", Graph: "*", EntityKind: "NODE", Properties: []string{"secret"}}
	for _, test := range []struct {
		roles      []string
		privileges map[string][]Privilege
		filtered   bool
	}{
		{[]string{"reader"}, nil, false},
		{[]string{"admin"}, nil, false},
		{[]string{"publisher", "extra"}, map[string][]Privilege{"extra": {{Effect: "GRANT", Action: "WRITE", Scope: "GRAPH", Graph: "*"}}}, false},
		{[]string{"reader", "extra"}, map[string][]Privilege{"extra": {deny}}, true},
		{[]string{"reader"}, map[string][]Privilege{"public": {deny}}, true},
		{nil, nil, true},
		{[]string{"extra"}, nil, true},
	} {
		server.rolePrivileges = test.privileges
		_, filter, err := accessFiltersOf(server, &connState{database: "neo4j", principal: "alice", roles: test.roles}, nil)
		if err != nil || (filter != nil) != test.filtered {
			t.Errorf("roles %v with %v: has a filter: %v, want %v; %v", test.roles, test.privileges, filter != nil, test.filtered, err)
		}
	}
}
