package boltserver

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// A variable that FOREACH declares again does not have the labels, and so not
// the privileges, of the outer variable.
func TestForeachVariablePrivileges(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server := NewServerWithAuth(database, "test", "neo4j", "password")
	run := func(role, query string) error {
		cs := &connState{principal: "user", roles: []string{role}, database: "neo4j"}
		if role == "admin" {
			cs.principal = "neo4j"
		}
		params := cypher.Params{}
		if err := server.authorizeQueryWithParams(cs, query, params); err != nil {
			return err
		}
		_, err := server.executeQuery(cs, query, params)
		return err
	}
	for _, setup := range []string{
		"CREATE (:P)-[:R]->(:Q), (:Secret {k: 0})", "CREATE ROLE one", "GRANT ACCESS ON DATABASE * TO one", "GRANT MATCH {*} ON GRAPH * TO one",
		"GRANT CREATE ON GRAPH * NODES P, Q, Secret TO one", "GRANT CREATE ON GRAPH * RELATIONSHIPS R, S TO one",
		"GRANT SET PROPERTY {k} ON GRAPH * NODES P TO one", "GRANT SET PROPERTY {k} ON GRAPH * RELATIONSHIPS R TO one",
	} {
		if err := run("admin", setup); err != nil {
			t.Fatalf("%s: %v", setup, err)
		}
	}
	for query, allowed := range map[string]bool{
		"MATCH (n:P) FOREACH (x IN [1] | SET n.k = 1)":                                                true,
		"MATCH (n:P) FOREACH (x IN [1] | CREATE (n:Secret))":                                          true,
		"MATCH (n:P) FOREACH (x IN [1] | CREATE (n:P) SET n.k = 1)":                                   true,
		"FOREACH (x IN [1] | CREATE (n:P) SET n.k = 1) FOREACH (x IN [1] | CREATE (n:P) SET n.k = 1)": true,
		"MATCH (n:P) FOREACH (x IN [1] | CREATE (n:Secret) SET n.k = 1)":                              false,
		"MATCH (n:P) FOREACH (x IN [1] | MERGE (n:Secret) SET n.k = 1)":                               false,
		"MATCH (n:P) FOREACH (x IN [1] | MERGE (n:Secret) ON MATCH SET n.k = 1)":                      false,
		"MATCH (n:P) FOREACH (x IN [1] | CREATE (n))":                                                 false,
		"MATCH (n:P) FOREACH (x IN [1] | FOREACH (y IN [1] | CREATE (n:Secret) SET n.k = 1))":         false,
		"MATCH (n:P)-[r:R]->(m:Q) FOREACH (x IN [1] | CREATE (n)-[r:S]->(m) SET r.k = 1)":             false,
		"MATCH (n:P)-[r:R]->(m:Q) FOREACH (x IN [1] | CREATE (n)-[r:R]->(m) SET r.k = 1)":             true,
	} {
		if err := run("one", query); (err == nil) != allowed {
			t.Errorf("%s: %v, want allowed = %v", query, err, allowed)
		}
	}
}
