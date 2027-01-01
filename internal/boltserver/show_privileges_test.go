package boltserver

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// The query on the table of a SHOW command needs the privileges of any query.
func TestShowCommandsNeedPrivilegesForTheirQuery(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server := NewServerWithUsers(database, "test", map[string]User{"alice": {Password: "secret", Roles: []string{"analyst"}}})
	admin := &connState{principal: "admin", roles: []string{"admin"}, database: "neo4j"}
	for _, command := range []string{"CREATE ROLE analyst", "GRANT ACCESS ON DATABASE neo4j TO analyst"} {
		if _, handled, err := server.executeAdminQueryWithParams(admin, command, nil); !handled || err != nil {
			t.Fatalf("%s: %v, %v", command, handled, err)
		}
	}
	alice := &connState{principal: "alice", roles: []string{"analyst"}, database: "neo4j"}
	if _, err := database.Query("CREATE (:Secret {name: 'x'})"); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"SHOW FUNCTIONS ", "SHOW PROCEDURES ", "SHOW FUNCTIONS EXECUTABLE "} {
		for _, tail := range []string{
			"YIELD name",
			"YIELD name WHERE name = 'abs' RETURN count(*)",
			"YIELD name ORDER BY size(name) LIMIT 1",
		} {
			if err := server.authorizeQuery(alice, table+tail); err != nil {
				t.Errorf("%s%s: %v", table, tail, err)
			}
		}
		for _, tail := range []string{
			"YIELD name CREATE (:Secret)",
			"YIELD name RETURN name UNION SHOW INDEXES YIELD name RETURN name",
		} {
			if err := server.authorizeQuery(alice, table+tail); err == nil {
				t.Errorf("%s%s: allowed without the privilege", table, tail)
			}
		}
		for _, tail := range []string{
			"YIELD name MATCH (n) RETURN n",
			"YIELD name WITH name WHERE COUNT { MATCH (:Secret) } > 0 RETURN name",
			"YIELD name WHERE EXISTS { MATCH (:Secret) }",
			"YIELD name WHERE EXISTS { MATCH (:Secret) } RETURN name",
			"YIELD name WHERE EXISTS { MATCH (:Secret) } WITH name RETURN name",
			"WHERE EXISTS { MATCH (:Secret) }",
			"YIELD name WHERE EXISTS { MATCH (:Secret) } RETURN name UNION MATCH (n) RETURN n.name AS name",
		} {
			wantNothing(t, server, alice, table+tail)
		}
	}
}
