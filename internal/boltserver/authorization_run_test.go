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
			err := server.authorizeQueryWithParams(&connState{database: "gql", principal: user, roles: roles}, query, cypher.Params{"__gql.cancel": cancellation})
			if err != nil {
				t.Errorf("%s: %v", query, err)
			}
			if ran, want := cancellation.asked != 0, runs && restricted; ran != want {
				t.Errorf("%s: the check of the privileges of %s ran the query: %v, want %v", query, user, ran, want)
			}
		}
	}
	bob := &connState{database: "gql", principal: "bob", roles: server.users["bob"].Roles}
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
