package boltserver

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

func TestServerProceduresInsideQueries(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	for _, name := range []string{"one", "two"} {
		if _, err := manager.CreateServer(name, "127.0.0.1:1"); err != nil {
			t.Fatal(err)
		}
		if err := manager.EnableServer(name, map[string]any{"modeConstraint": "SECONDARY"}); err != nil {
			t.Fatal(err)
		}
	}
	server := NewServerWithManagerUsers(manager, "test", map[string]User{
		"neo4j": {Password: "password", Roles: []string{"admin"}}, "ann": {Password: "password", Roles: []string{"reader"}},
	})
	run := func(user, role, query string) string {
		result, err := server.executeQuery(&connState{principal: user, roles: []string{role}, database: "system"}, query, nil)
		if err != nil {
			return err.Error()
		}
		return fmt.Sprint(result.Rows)
	}
	const states = "SHOW SERVERS YIELD name, state WHERE name IN ['one', 'two'] RETURN collect(state) AS states"
	for _, step := range []struct{ query, want string }{
		{"SHOW SERVERS YIELD name, modeConstraint AS mode WHERE mode = 'SECONDARY' CALL dbms.cluster.cordonServer(name) RETURN count(*) AS n", "[[2]]"},
		{states, "[[[Cordoned Cordoned]]]"},
		{"CALL dbms.cluster.uncordonServer('one') RETURN 1 AS n", "[[1]]"},
		{states, "[[[Enabled Cordoned]]]"},
		{"CALL dbms.showTopologyGraphConfig() YIELD defaultDatabase AS d, autoEnableFreeServers AS e WHERE NOT e RETURN d + '!' AS d", "[[neo4j!]]"},
		{"CYPHER 25 CALL dbms.cluster.reallocateDatabase('neo4j', true) YIELD database RETURN count(*) AS n", "[[0]]"},
		{"CYPHER 25 CALL dbms.cluster.uncordonServer('two')", "There is no procedure"},
		{"CALL dbms.cluster.cordonServer(1)", "Type mismatch: expected String but was Integer"},
		{"CALL dbms.cluster.cordonServer('nope')", "Could not cordon server 'nope'. Server 'nope' does not exist."},
	} {
		if got := run("neo4j", "admin", step.query); got != step.want && !strings.Contains(got, step.want) {
			t.Errorf("%s:\n got %s\nwant %s", step.query, got, step.want)
		}
	}
	for _, query := range []string{
		"CALL dbms.cluster.cordonServer('one')",
		"CALL dbms.showTopologyGraphConfig() YIELD defaultDatabase AS d RETURN d",
		"CALL dbms.setDefaultDatabase('neo4j') YIELD result RETURN result",
		"CALL db.ping() YIELD success CALL dbms.cluster.cordonServer('one') RETURN success",
	} {
		if err := server.authorizeQuery(&connState{principal: "ann", roles: []string{"reader"}, database: "system"}, query); err == nil {
			t.Errorf("a reader may run %s", query)
		}
	}
	if got := run("neo4j", "admin", states); got != "[[[Enabled Cordoned]]]" {
		t.Errorf("states at the end: %s", got)
	}
}
