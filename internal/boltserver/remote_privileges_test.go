package boltserver

import (
	"fmt"
	"net"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// Who can access a remote alias may do there what the user of the alias may do.
// The local privileges decide only about the access.
func TestRemoteServerDecidesAboutPrivileges(t *testing.T) {
	far, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer far.Close()
	if _, err := far.QueryParams("neo4j", "CREATE (:A {k: 1})", nil); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go NewServerWithManagerUsers(far, "test", map[string]User{
		"ed": {Password: "password", Roles: []string{"editor"}}, "rita": {Password: "password", Roles: []string{"reader"}},
	}).Serve(listener)
	near, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer near.Close()
	if err := near.CreateComposite("all"); err != nil {
		t.Fatal(err)
	}
	for name, user := range map[string]string{"writable": "ed", "readable": "rita", "all.far": "ed", "closed": "ed"} {
		if err := near.CreateRemoteAliasWithOptions(name, "neo4j", "bolt://"+listener.Addr().String(), user, "password", map[string]any{"ssl_enforced": false}, "", nil); err != nil {
			t.Fatal(err)
		}
	}
	server := NewServerWithManagerUsers(near, "test", map[string]User{"bob": {Roles: []string{"reader", "careful"}}})
	server.rolePrivileges["careful"] = []Privilege{
		{Effect: "DENY", Scope: "DATABASE", Action: "ACCESS", Graph: "closed"},
		{Effect: "DENY", Scope: "GRAPH", Action: "MATCH", Graph: "*", EntityKind: "NODE", Elements: []string{"*"}, Properties: []string{"*"}},
	}
	for _, test := range []struct {
		database, query string
		allowed         bool
	}{
		{"neo4j", "CREATE (:A)", false},
		{"neo4j", "USE writable CREATE (:A {k: 2})", true},
		{"neo4j", "USE writable MERGE (n:A {k: 2}) SET n.k = 3", true},
		{"neo4j", "USE writable CREATE (:New)", false}, // the user of the alias is an editor
		{"writable", "MATCH (n:A {k: 3}) DETACH DELETE n", true},
		{"writable", "CALL db.createLabel('A')", true},
		{"neo4j", "USE readable MATCH (n:A) RETURN n", true},
		{"neo4j", "USE readable CREATE (:A)", false},
		{"neo4j", "USE closed MATCH (n) RETURN n", false},
		{"all", "CALL { USE all.far CREATE (n:A {k: 4}) RETURN n.k AS k } RETURN k", true},
		{"all", "USE all.far MATCH (n:A {k: 4}) DELETE n", true},
	} {
		cs := &connState{principal: "bob", roles: []string{"reader", "careful"}, database: test.database}
		params := cypher.Params{}
		err := server.authorizeQueryWithParams(cs, test.query, params)
		if err == nil {
			_, err = server.executeQuery(cs, test.query, params)
		}
		if (err == nil) != test.allowed {
			t.Errorf("%s: %v, want allowed = %v", test.query, err, test.allowed)
		}
	}
	result, err := far.QueryParams("neo4j", "MATCH (n) RETURN labels(n), n.k", nil)
	if got := fmt.Sprint(result.Rows); err != nil || got != "[[[A] 1]]" {
		t.Errorf("the remote database has %s, %v", got, err)
	}
}
