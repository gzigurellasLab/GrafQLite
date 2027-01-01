package boltserver

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// A query can use one name for several variables: after WITH, in a subquery and
// in each part of a UNION. A write needs the privileges for the variable that
// it changes, not for another one with the same name.
func TestVariablePrivileges(t *testing.T) {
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
		"CREATE (:P)-[:R]->(:Q), (:Secret {k: 0})-[:S]->(:Q)", "CREATE ROLE one", "GRANT ACCESS ON DATABASE * TO one", "GRANT MATCH {*} ON GRAPH * TO one",
		"GRANT CREATE ON GRAPH * NODES P, Secret TO one", "GRANT SET PROPERTY {k} ON GRAPH * NODES P TO one", "GRANT DELETE ON GRAPH * NODES P TO one", "GRANT SET PROPERTY {k} ON GRAPH * RELATIONSHIPS R TO one",
	} {
		if err := run("admin", setup); err != nil {
			t.Fatalf("%s: %v", setup, err)
		}
	}
	for query, allowed := range map[string]bool{
		"MATCH (n:P) CALL { MATCH (n:P) SET n.k = 1 } RETURN 1 AS x":                      true,
		"MATCH (n:P) CALL { WITH n SET n.k = 1 } RETURN 1 AS x":                           true,
		"MATCH (n:P) CALL (n) { SET n.k = 1 } RETURN 1 AS x":                              true,
		"MATCH (n:P) CALL (*) { SET n.k = 1 } RETURN 1 AS x":                              true,
		"MATCH (n:P) CALL { MATCH (q:Q) RETURN count(q) AS c } SET n.k = 1":               true,
		"MATCH (n:P) CALL { MATCH (n:Secret) SET n.k = 1 } RETURN 1 AS x":                 false,
		"MATCH (n:P) CALL () { MATCH (n:Secret) SET n.k = 1 } RETURN 1 AS x":              false,
		"MATCH (n:P) CALL { CREATE (n:Secret) SET n.k = 1 } RETURN 1 AS x":                false,
		"MATCH (n:P) CALL { MATCH (n) SET n.k = 1 } RETURN 1 AS x":                        false,
		"MATCH (n:P) CALL () { MATCH (n) SET n.k = 1 } RETURN 1 AS x":                     false,
		"MATCH (n:Secret) CALL { MATCH (n:P) RETURN count(n) AS c } SET n.k = 1":          false,
		"MATCH (n:Secret) CALL () { MATCH (n:P) RETURN count(n) AS c } SET n.k = 1":       false,
		"MATCH (n:P) CALL { CALL { MATCH (n) SET n.k = 1 } RETURN 1 AS y } RETURN 1 AS x": false,

		"MATCH (n:P) CALL { RETURN 1 AS y UNION MATCH (n:Secret) SET n.k = 1 RETURN 1 AS y } RETURN 1 AS x":                      false,
		"MATCH (n:P) CALL { RETURN 1 AS y UNION MATCH (n) SET n.k = 1 RETURN 1 AS y } RETURN 1 AS x":                             false,
		"MATCH (n:P) CALL { WITH n RETURN 1 AS y UNION MATCH (n) SET n.k = 1 RETURN 1 AS y } RETURN 1 AS x":                      false,
		"MATCH (n:P) CALL { RETURN 1 AS y UNION WITH n SET n.k = 1 RETURN 1 AS y } RETURN 1 AS x":                                true,
		"MATCH (n:P) CALL (n) { RETURN 1 AS y UNION SET n.k = 1 RETURN 1 AS y } RETURN 1 AS x":                                   true,
		"MATCH (n:Secret) CALL (n) { RETURN 1 AS y UNION SET n.k = 1 RETURN 1 AS y } RETURN 1 AS x":                              false,
		"CALL { MATCH (n:P) RETURN n UNION MATCH (n:Secret) RETURN n } SET n.k = 1":                                              false,
		"CALL { MATCH (n:Secret) RETURN n UNION MATCH (n:P) RETURN n } SET n.k = 1":                                              false,
		"CALL { MATCH (n:P) RETURN n UNION MATCH (m:Secret) RETURN [m][0] AS n } SET n.k = 1":                                    false,
		"CALL { MATCH (n:P) RETURN n UNION MATCH (n:P) RETURN n } SET n.k = 1":                                                   true,
		"CALL { MATCH (n:P) RETURN n UNION CALL { MATCH (n:Secret) RETURN n UNION MATCH (n:P) RETURN n } RETURN n } SET n.k = 1": false,
		"CALL { RETURN 1 AS y UNION CREATE (:Other) RETURN 1 AS y } RETURN y":                                                    false,
		"CALL { RETURN 1 AS y UNION CALL dbms.setConfigValue('a', 'b') RETURN 1 AS y } RETURN y":                                 false,

		"MATCH (n:P) WITH 1 AS x MATCH (n:Secret) SET n.k = 1":                                                                  false,
		"MATCH (n:P) WITH 1 AS x MATCH (n) SET n.k = 1":                                                                         false,
		"MATCH (n:P) WITH n AS m MATCH (n) SET n.k = 1":                                                                         false,
		"MATCH (n:P) WITH n SET n.k = 1":                                                                                        true,
		"MATCH (n:P) WITH * SET n.k = 1":                                                                                        true,
		"MATCH (n:P) RETURN 1 AS x UNION MATCH (n) SET n.k = 1 RETURN 1 AS x":                                                   false,
		"MATCH (n:P) RETURN 1 AS x UNION MATCH (n:Secret) SET n.k = 1 RETURN 1 AS x":                                            false,
		"MATCH (n:P) RETURN 1 AS x UNION RETURN 1 AS x UNION MATCH (n) SET n.k = 1 RETURN 1 AS x":                               false,
		"MATCH (n:P) RETURN 1 AS x UNION MATCH (n:P) SET n.k = 1 RETURN 1 AS x":                                                 true,
		"MATCH (n) RETURN 1 AS x UNION MATCH (n:P) SET n.k = 1 RETURN 1 AS x":                                                   true,
		"CYPHER 25 MATCH (n:P) RETURN 1 AS x NEXT MATCH (n) SET n.k = 1":                                                        false,
		"CYPHER 25 MATCH (n:P) RETURN 1 AS x UNION RETURN 1 AS x NEXT MATCH (n) SET n.k = 1":                                    false,
		"MATCH (n:P) WITH collect(n) AS l UNWIND l AS n SET n.k = 1":                                                            true,
		"MATCH (n:P), (m:Secret) WITH m AS n SET n.k = 1":                                                                       false,
		"MATCH (n:P), (m:Secret) WITH [m] AS l UNWIND l AS n SET n.k = 1":                                                       false,
		"MATCH (n:P|Secret) SET n.k = 1":                                                                                        false,
		"MATCH (n:!P) SET n.k = 1":                                                                                              false,
		"MATCH (n:P&!Q) SET n.k = 1":                                                                                            true,
		"MATCH (n:%) SET n.k = 1":                                                                                               false,
		"MATCH (n) WHERE n:Secret SET n.k = 1":                                                                                  false,
		"MATCH (m:P) MATCH (n:Secret) WITH collect(n) AS l DELETE l[0]":                                                         false,
		"MATCH (n:Secret) WITH {a: n} AS m DELETE m.a":                                                                          false,
		"MATCH (n:P) WITH collect(n) AS l MATCH (n:Secret) WITH collect(n) AS l UNWIND l AS x SET x.k = 1":                      false,
		"MATCH (n:P) WITH collect(n) AS l WITH 1 AS y MATCH (m:Secret) WITH [m] AS l UNWIND l AS x SET x.k = 1":                 false,
		"MATCH (n:P) CALL (n) { WITH n AS m MATCH (n:Secret) SET n.k = 1 } RETURN 1 AS x":                                       true, // no node has both labels
		"MATCH (n:Secret) CALL (n) { RETURN n AS m } SET m.k = 1":                                                               false,
		"MATCH (n:P) CALL (n) { RETURN n AS m } SET m.k = 1":                                                                    true,
		"CALL { MATCH (n:P) RETURN n } SET n.k = 1":                                                                             true,
		"CALL { MATCH (n) RETURN n } SET n.k = 1":                                                                               false,
		"MATCH (n:P) WITH 1 AS x CALL { MATCH (n:Secret) RETURN n } SET n.k = 1":                                                false,
		"MATCH (n:P) FOREACH (n IN [1] | CREATE (:P)) SET n.k = 1":                                                              true,
		"MATCH (n:P), (m:Secret) FOREACH (n IN [m] | SET n.k = 1)":                                                              false,
		"CYPHER 25 MATCH (n:P) RETURN n UNION MATCH (n:P) RETURN n NEXT SET n.k = 1":                                            true,
		"CYPHER 25 MATCH (n:P) RETURN n UNION MATCH (n:P) RETURN n NEXT WITH 1 AS x MATCH (n:Secret) SET n.k = 1":               false,
		"CYPHER 25 MATCH (n:P) RETURN n UNION MATCH (n:P) RETURN n NEXT CALL () { MATCH (n:Secret) SET n.k = 1 } RETURN 1 AS x": false,
		"CYPHER 25 WHEN true THEN { MATCH (n:P) WITH 1 AS x MATCH (n:Secret) SET n.k = 1 }":                                     false,
		"MATCH (n:$any(['P', 'Secret'])) SET n.k = 1":                                                                           false,
		"MATCH (n:$all(['P', 'Q'])) SET n.k = 1":                                                                                true,
		"MATCH (n:$(['P'])) SET n.k = 1":                                                                                        true,
		"MATCH ()-[r:R|S]->() SET r.k = 1":                                                                                      false,
		"MATCH ()-[r:R]->() SET r.k = 1":                                                                                        true,
		"MATCH (n:Secret)-[r:R]->() WITH r AS n SET n.k = 1":                                                                    true,
	} {
		if err := run("one", query); (err == nil) != allowed {
			t.Errorf("%s: %v, want allowed = %v", query, err, allowed)
		}
	}
}
