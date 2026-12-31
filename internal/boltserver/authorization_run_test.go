package boltserver

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// countedCancellation counts how often a running query asks whether to stop.
type countedCancellation struct{ asked int }

func (c *countedCancellation) IsCancelled() bool { c.asked++; return false }

// The check of the privileges runs a query only to learn the names that are not
// in its text, and only if they matter.
func TestAuthorizationRunsFewQueries(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	runQueryOn(t, database, "CREATE (:A {x: 1})-[:T]->(:B)")
	server := NewServerWithUsers(database, "test", map[string]User{"alice": {Roles: []string{"publisher"}}, "bob": {Roles: []string{"publisher", "careful"}}})
	server.rolePrivileges = map[string][]Privilege{"careful": {{Effect: "DENY", Action: "CREATE", Scope: "GRAPH", Graph: "*", EntityKind: "NODE", Elements: []string{"Secret"}}}}
	for query, runs := range map[string]bool{
		"CREATE (:A)-[:T]->(:B)":                         false,
		"MATCH (a) CREATE (a)-[:T]->(:B) SET a:A":        false,
		"UNWIND range(1, 5) AS x MERGE (:A {x: x})":      false,
		"MATCH (a) SET a.x = 1 REMOVE a:B":               false,
		"CREATE ()":                                      false,
		"WITH 'A' AS name CREATE (:$(name))":             true,
		"WITH 'T' AS name CREATE (:A)-[:$(name)]->(:B)":  true,
		"MATCH (n:A) WITH n, 'B' AS name SET n:$(name)":  true,
		"MATCH (n:A) WITH n, {x: 1} AS map SET n += map": true,
	} {
		for user, restricted := range map[string]bool{"alice": false, "bob": true} {
			roles := server.users[user].Roles
			cancellation := &countedCancellation{}
			err := server.authorizeQueryWithParams(&connState{database: "neo4j", principal: user, roles: roles}, query, cypher.Params{"__gql.cancel": cancellation})
			if err != nil {
				t.Errorf("%s: %v", query, err)
			}
			if ran, want := cancellation.asked != 0, runs && restricted; ran != want {
				t.Errorf("%s: the check of the privileges of %s ran the query: %v, want %v", query, user, ran, want)
			}
		}
	}
	bob := &connState{database: "neo4j", principal: "bob", roles: server.users["bob"].Roles}
	if err := server.authorizeQueryWithParams(bob, "WITH 'Secret' AS name CREATE (:$(name))", nil); err == nil {
		t.Error("a denied label was accepted")
	}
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
		filter, err := server.entityPropertyAccessFilter(&connState{database: "neo4j", principal: "alice", roles: test.roles}, "neo4j", nil)
		if err != nil || (filter != nil) != test.filtered {
			t.Errorf("roles %v with %v: has a filter: %v, want %v; %v", test.roles, test.privileges, filter != nil, test.filtered, err)
		}
	}
}
