package boltserver

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

func TestQuarantineProcedures(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	for _, name := range []string{"films", "garden"} {
		if err := manager.Create(name); err != nil {
			t.Fatal(err)
		}
	}
	server := NewServerWithManagerUsers(manager, "test", map[string]User{
		"ann": {Password: "password", Roles: []string{"admin"}}, "bob": {Password: "password", Roles: []string{"architect"}},
	})
	const states = "SHOW DATABASES YIELD name, currentStatus AS s WHERE s <> 'online' RETURN collect(name + ' ' + s) AS s"
	for _, step := range []struct{ user, database, query, want string }{
		{"ann", "system", "CALL dbms.quarantineDatabase('films', true, 'broken disk')", "[[films true Database quarantined]]"},
		{"ann", "system", "SHOW DATABASE films YIELD statusMessage AS m RETURN m STARTS WITH 'By ann at ' AND m ENDS WITH 'Z: broken disk' AS m", "[[true]]"},
		{"ann", "films", "RETURN 1", "Database 'films' is unavailable"},
		{"ann", "system", "START DATABASE films", "is quarantined"},
		{"ann", "system", "CALL dbms.quarantineDatabase('films', false) YIELD quarantined RETURN quarantined", "[[false]]"},
		{"ann", "films", "RETURN 1", "[[1]]"},
		{"ann", "system", "UNWIND ['films', 'garden'] AS name CALL dbms.quarantineDatabase(name, true) YIELD result RETURN count(*)", "UNWIND"},
		{"ann", "system", "SHOW DATABASES YIELD name WHERE name IN ['films', 'garden'] CALL dbms.quarantineDatabase(name, true) YIELD quarantined RETURN count(*) AS n", "[[2]]"},
		{"ann", "system", states, "[[[films quarantined garden quarantined]]]"},
		// The example of the manual.
		{"ann", "system", "CYPHER 25 SHOW DATABASES YIELD name AS database, serverID AS server, currentStatus WHERE currentStatus = 'quarantined' CALL dbms.unquarantineDatabase(server, database)", "[]"},
		{"ann", "system", states, "[[[]]]"},
		{"ann", "system", "CYPHER 25 CALL dbms.unquarantineDatabase('0c000000', 'neo4j')", "Cannot find server: 0c000000"},
		{"ann", "system", "CYPHER 25 CALL dbms.quarantineDatabase('films', true)", "There is no procedure"},
		{"bob", "system", "CALL dbms.quarantineDatabase('films', true)", "privilege"},
		{"bob", "system", "CALL dbms.unquarantineDatabase('x', 'films')", "privilege"},
	} {
		roles := map[string][]string{"ann": {"admin"}, "bob": {"architect"}}[step.user]
		cs := &connState{principal: step.user, roles: roles, database: step.database}
		got := ""
		if err := server.authorizeQuery(cs, step.query); err != nil {
			got = err.Error()
		} else if result, err := server.executeQuery(cs, step.query, cypher.Params{"__gql.principal": step.user}); err != nil {
			got = err.Error()
		} else {
			got = fmt.Sprint(result.Rows)
		}
		if got != step.want && (strings.HasPrefix(step.want, "[") || !strings.Contains(got, step.want)) {
			t.Errorf("%s: %s\n got %s\nwant %s", step.user, step.query, got, step.want)
		}
	}
}
