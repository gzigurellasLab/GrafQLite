package boltserver

import (
	"sort"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

func TestConnectionProceduresNeedPrivileges(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server := NewServerWithUsers(database, "test", map[string]User{
		"neo4j": {Password: "password", Roles: []string{"admin"}},
		"ann":   {Password: "password", Roles: []string{"reader"}},
		"bob":   {Password: "password", Roles: []string{"reader"}},
	})
	users := map[string]*connState{}
	for name, role := range map[string]string{"neo4j": "admin", "ann": "reader", "bob": "reader"} {
		users[name] = &connState{principal: name, roles: []string{role}, database: "neo4j", connectionID: "bolt-" + name}
		server.registerConnection(users[name])
	}
	list := func(user string) string {
		cs := users[user]
		params := cypher.Params{"__gql.connections": server.visibleConnections(cs)}
		if err := server.authorizeQueryWithParams(cs, "CALL dbms.listConnections()", params); err != nil {
			t.Fatal(err)
		}
		result, err := server.executeQuery(cs, "CALL dbms.listConnections() YIELD username", params)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, row := range result.Rows {
			names = append(names, row[0].(string))
		}
		sort.Strings(names)
		return strings.Join(names, " ")
	}
	if got := list("neo4j"); got != "ann bob neo4j" {
		t.Errorf("an administrator sees %q", got)
	}
	if got := list("ann"); got != "ann" {
		t.Errorf("a reader sees %q", got)
	}
	if err := server.authorizeQuery(users["neo4j"], "CALL db.clearQueryCaches()"); err != nil {
		t.Error(err)
	}
	if err := server.authorizeQuery(users["ann"], "CALL db.clearQueryCaches()"); err == nil {
		t.Error("a reader can clear the query caches")
	}
}
