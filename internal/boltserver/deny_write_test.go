package boltserver

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// A denied write privilege protects every element with the label or type, also
// when the query does not name it.
func TestDenyProtectsWrittenElements(t *testing.T) {
	for _, test := range []struct {
		deny, query string
		allowed     bool
	}{
		{"SET PROPERTY {k} ON GRAPH * NODES Secret", "MATCH (n:P) SET n.k = 1", false},
		{"SET PROPERTY {k} ON GRAPH * NODES Secret", "MATCH (n:P) SET n.j = 1", true},
		{"SET PROPERTY {k} ON GRAPH * NODES Secret", "MATCH (n:Q) SET n.k = 1", true},
		{"SET PROPERTY {k} ON GRAPH * NODES Secret", "MATCH (n) SET n.k = 1", false},
		{"SET PROPERTY {k} ON GRAPH * NODES Secret", "MATCH (n:P) SET n = {j: 1}", false},
		{"SET PROPERTY {k} ON GRAPH * NODES Secret", "MATCH (n:P) SET n += {k: 1}", false},
		{"SET PROPERTY {k} ON GRAPH * NODES Secret", "MATCH (n:P) SET n += {j: 1}", true},
		{"SET PROPERTY {k} ON GRAPH * NODES Secret", "MATCH (n:P) SET n[$key] = 1", false},
		{"SET PROPERTY {k} ON GRAPH * NODES Secret", "MATCH (n:P) REMOVE n.k", false},
		{"SET PROPERTY {k} ON GRAPH * NODES Secret", "MATCH (n:P) FOREACH (x IN [1] | SET n.k = 1)", false},
		{"SET PROPERTY {k} ON GRAPH * NODES Secret", "MATCH (n:P) CALL (n) { SET n.k = 1 }", false},
		{"SET PROPERTY {k} ON GRAPH * NODES Secret", "MERGE (n:P {k: 0}) ON MATCH SET n.k = 1", false},
		{"SET PROPERTY {k} ON GRAPH * NODES Secret", "MATCH (n:P) CALL db.create.setNodeVectorProperty(n, 'k', [1.0]) RETURN 1 AS x", false},
		{"SET PROPERTY {k} ON GRAPH * NODES Secret", "MATCH (n:P) CALL db.create.setNodeVectorProperty(n, 'j', [1.0]) RETURN 1 AS x", true},
		{"SET PROPERTY {k} ON GRAPH * RELATIONSHIPS R", "MATCH ()-[r]->() SET r.k = 1", false},
		{"SET PROPERTY {k} ON GRAPH * RELATIONSHIPS S", "MATCH ()-[r]->() SET r.k = 1", true},
		{"DELETE ON GRAPH * NODES Secret", "MATCH (n:P) DETACH DELETE n", false},
		{"DELETE ON GRAPH * NODES Secret", "MATCH (n:Q) DETACH DELETE n", true},
		{"DELETE ON GRAPH * RELATIONSHIPS R", "MATCH (n:Q) DETACH DELETE n", false},
		{"DELETE ON GRAPH * RELATIONSHIPS R", "MATCH ()-[r]->() DELETE r", false},
		{"CREATE ON GRAPH * NODES Secret", "CREATE (:$($label))", false},
		{"CREATE ON GRAPH * NODES Secret", "UNWIND ['Secret'] AS l CREATE (:$(l))", false},
		{"CREATE ON GRAPH * NODES Secret", "UNWIND ['Q'] AS l CREATE (:$(l))", true},
		{"CREATE ON GRAPH * RELATIONSHIPS R", "UNWIND ['R'] AS t MATCH (n:Q) CREATE (n)-[:$(t)]->(n)", false},
		{"SET LABEL Secret ON GRAPH *", "UNWIND ['Secret'] AS l MATCH (n:Q) SET n:$(l)", false},
		{"SET LABEL Secret ON GRAPH *", "UNWIND ['P'] AS l MATCH (n:Q) SET n:$(l)", true},
		{"REMOVE LABEL Secret ON GRAPH *", "UNWIND ['Secret'] AS l MATCH (n:P) REMOVE n:$(l)", false},
		{"WRITE ON GRAPH *", "MATCH (n:Q) SET n.k = 1", false},
	} {
		database, err := db.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		server := NewServerWithAuth(database, "test", "neo4j", "password")
		run := func(role, query string) error {
			cs := &connState{principal: "user", roles: []string{role}, database: "neo4j"}
			if role == "admin" {
				cs.principal = "neo4j"
			}
			params := cypher.Params{"key": "k", "label": "Secret"}
			if err := server.authorizeQueryWithParams(cs, query, params); err != nil {
				return err
			}
			_, err := server.executeQuery(cs, query, params)
			return err
		}
		for _, setup := range []string{
			"CREATE (:P:Secret {k: 0, j: 0})-[:R {k: 0}]->(:Q {k: 0, j: 0})",
			"CREATE ROLE one", "DENY " + test.deny + " TO one",
		} {
			if err := run("admin", setup); err != nil {
				t.Fatalf("%s: %v", setup, err)
			}
		}
		for _, grant := range []string{"ACCESS ON DATABASE *", "NAME MANAGEMENT ON DATABASE *", "MATCH {*} ON GRAPH *", "WRITE ON GRAPH *"} {
			if err := run("admin", "GRANT "+grant+" TO one"); err != nil {
				t.Fatalf("%s: %v", grant, err)
			}
		}
		err = run("one", test.query)
		if (err == nil) != test.allowed {
			t.Errorf("DENY %s, %s: %v, want allowed = %v", test.deny, test.query, err, test.allowed)
		} else if err != nil && boltErrorCode(err) != "Neo.ClientError.Security.Forbidden" {
			t.Errorf("%s: code of %v is %s", test.query, err, boltErrorCode(err))
		}
		database.Close()
	}
}
