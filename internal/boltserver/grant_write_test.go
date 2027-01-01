package boltserver

import (
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// What a query may write depends on the elements that it writes, not on the
// labels and types in its text.
func TestGrantsProtectWrittenElements(t *testing.T) {
	type privileges []string
	type queries map[string]bool // whether they are allowed
	for _, test := range []struct {
		privileges privileges
		queries    queries
	}{
		{privileges{"GRANT CREATE ON GRAPH * NODES A"}, queries{
			"CREATE (:A)":                      true,
			"CREATE (:B)":                      false,
			"CREATE (:A:B)":                    false,
			"CREATE ()":                        false,
			"CREATE (:A)-[:R]->(:A)":           false,
			"UNWIND ['A'] AS x CREATE (:$(x))": true,
			"UNWIND ['B'] AS x CREATE (:$(x))": false,
			"UNWIND [] AS x CREATE (:B)":       true,
			"CREATE (:A {k:1})":                false,
		}},
		{privileges{"GRANT CREATE ON GRAPH * NODES *"}, queries{
			"CREATE ()":              true,
			"CREATE (:B)":            true,
			"CREATE ({k:1})":         false,
			"CREATE (:A)-[:R]->(:B)": false,
		}},
		{privileges{"GRANT CREATE ON GRAPH * RELATIONSHIPS R"}, queries{
			"MATCH (a:A),(b:B) CREATE (a)-[:R]->(b)":                      true,
			"MATCH (a:A),(b:B) CREATE (a)-[:S]->(b)":                      false,
			"MATCH (a:A),(b:B) UNWIND ['R'] AS t CREATE (a)-[:$(t)]->(b)": true,
			"MATCH (a:A),(b:B) CREATE (a)-[:R {w:1}]->(b)":                false,
		}},
		{privileges{"GRANT DELETE ON GRAPH * NODES A"}, queries{
			"MATCH (n:A {k:9}) DELETE n":             true,
			"MATCH (n {k:9}) DELETE n":               true,
			"MATCH (n {k:8}) DELETE n":               false,
			"MATCH (n:B) WHERE NOT (n)--() DELETE n": false,
			"MATCH (n {k:77}) DELETE n":              true,
			"MATCH (n:A {k:1}) DETACH DELETE n":      false,
			"MATCH ()-[r]->() DELETE r":              false,
			"MATCH (n {k:9}) DETACH DELETE n":        true,
		}},
		{privileges{"GRANT DELETE ON GRAPH * ELEMENTS A, R"}, queries{
			"MATCH (n:A {k:1}) DETACH DELETE n": true,
			"MATCH ()-[r {w:1}]->() DELETE r":   true,
			"MATCH ()-[r]->() DELETE r":         false,
			"MATCH ()-[r:S]->() DELETE r":       false,
			"MATCH (n {k:2}) DETACH DELETE n":   false,
		}},
		{privileges{"GRANT SET PROPERTY {k} ON GRAPH * NODES A"}, queries{
			"MATCH (n:A) SET n.k = 5":           true,
			"MATCH (n {k:9}) SET n.k = 5":       true,
			"MATCH (n) SET n.k = 5":             false,
			"MATCH (n:A) SET n.v = 5":           false,
			"MATCH (n:A) SET n += {k: 5}":       true,
			"MATCH (n:A) SET n += {k: 5, v: 1}": false,
			"MATCH (n {k:9}) SET n = {k: 5}":    true,
			"MATCH (n:A {k:1}) SET n = {k: 5}":  false,
			"MATCH (n:A) REMOVE n.k":            true,
			"MATCH (n:A) REMOVE n.v":            false,
			"MATCH (n:C) SET n.k = 5":           false,
			"MATCH (n:A) SET n['k'] = 5":        true,
			"MATCH ()-[r]->() SET r.w = 5":      false,
			"MATCH (n {k:77}) SET n.v = 1":      true,
		}},
		{privileges{"GRANT SET PROPERTY {w} ON GRAPH * RELATIONSHIPS R"}, queries{
			"MATCH ()-[r:R]->() SET r.w = 5":     true,
			"MATCH ()-[r {w:1}]->() SET r.w = 5": true,
			"MATCH ()-[r]->() SET r.w = 5":       false,
			"MATCH ()-[r:R]->() SET r.x = 5":     false,
		}},
		{privileges{"GRANT SET LABEL C ON GRAPH *"}, queries{
			"MATCH (n:A) SET n:C":      true,
			"MATCH (n:A) SET n:B":      false,
			"MATCH (n:A) SET n:C:B":    false,
			"MATCH (n:A) REMOVE n:A":   false,
			"MATCH (n:A) SET n:$('C')": true,
			"MATCH (n:A) SET n:$('B')": false,
		}},
		{privileges{"GRANT REMOVE LABEL A ON GRAPH *"}, queries{
			"MATCH (n:A) REMOVE n:A": true,
			"MATCH (n:B) REMOVE n:B": false,
			"MATCH (n:A) SET n:A":    false,
		}},
		{privileges{"GRANT CREATE ON GRAPH * NODES A", "GRANT SET PROPERTY {k} ON GRAPH * NODES A"}, queries{
			"CREATE (:A {k:1})":                          true,
			"CREATE (:A {v:1})":                          false,
			"MERGE (:A {k:1})":                           true,
			"MERGE (:A {k:77})":                          true,
			"MERGE (:B {k:77})":                          false,
			"MERGE (:B {k:8})":                           true,
			"MERGE (n:A {k:1}) ON MATCH SET n.k = 3":     true,
			"MERGE (n:A {k:1}) ON MATCH SET n.v = 3":     false,
			"MERGE (n:A {k:1}) ON CREATE SET n.v = 3":    true,
			"CREATE (n:A) SET n.k = 1":                   true,
			"UNWIND [{k:1}] AS m CREATE (n:A) SET n = m": true,
			"CREATE (:A $m)":                             true,
		}},
		// The same elements under other names.
		{privileges{"GRANT CREATE ON GRAPH * NODES A", "GRANT SET PROPERTY {k} ON GRAPH * NODES A"}, queries{
			"CYPHER 25 WHEN true THEN { CREATE (:A) } ELSE { CREATE (:B) }":                       true,
			"CYPHER 25 WHEN false THEN { CREATE (:A) } ELSE { CREATE (:B) }":                      false,
			"CYPHER 25 MATCH (n {k: 9}) LET m = n SET m.k = 5":                                    true,
			"CYPHER 25 MATCH (n {k: 8}) LET m = n SET m.k = 5":                                    false,
			"CYPHER 25 MATCH (n {k: 9}) RETURN n AS m NEXT SET m.k = 5":                           true,
			"CYPHER 25 MATCH (n {k: 8}) RETURN n AS m NEXT SET m.k = 5":                           false,
			"CYPHER 25 MATCH (n:A) RETURN n UNION MATCH (n {k: 8}) RETURN n NEXT SET n.k = 5":     false,
			"CYPHER 25 MATCH (n:A) RETURN n UNION MATCH (n {k: 9}) RETURN n NEXT SET n.k = 5":     true,
			"MATCH p = ({k: 9}) FOREACH (n IN nodes(p) | SET n.k = 5)":                            true,
			"MATCH p = ({k: 1})-->() FOREACH (n IN nodes(p) | SET n.k = 5)":                       false,
			"MATCH p = ({k: 1})-->() SET (nodes(p)[0]).k = 5":                                     true,
			"MATCH p = ({k: 1})-->() SET (nodes(p)[1]).k = 5":                                     false,
			"MATCH (n {k: 9}) WITH collect(n) AS list UNWIND list AS m SET m.k = 5":               true,
			"MATCH (n {k: 8}) WITH collect(n) AS list UNWIND list AS m SET m.k = 5":               false,
			"MATCH (n {k: 9}) WITH {x: n} AS map WITH map.x AS m SET m.k = 5":                     true,
			"MATCH (n {k: 8}) SET (CASE WHEN true THEN n END).k = 5":                              false,
			"CALL db.index.fulltext.queryNodes('texts', 'a') YIELD node SET node.k = 5":           true,
			"CALL db.index.fulltext.queryNodes('texts', 'b') YIELD node AS found SET found.k = 5": false,
		}},
		{privileges{"GRANT MERGE {*} ON GRAPH * NODES A"}, queries{
			"MERGE (:A {k:77})":          true,
			"MERGE (:B {k:77})":          false,
			"CREATE (:A {k:1})":          true,
			"MATCH (n:A) SET n.v = 1":    true,
			"MATCH (n:A {k:9}) DELETE n": false,
		}},
		{privileges{"GRANT WRITE ON GRAPH *", "DENY DELETE ON GRAPH * NODES A"}, queries{
			"MATCH (n {k:9}) DELETE n":        false,
			"MATCH (n {k:8}) DELETE n":        true,
			"MATCH (n {k:2}) DETACH DELETE n": false,
			"CREATE (:A {k:1})":               true,
		}},
		{privileges{"GRANT WRITE ON GRAPH *", "DENY SET PROPERTY {k} ON GRAPH * NODES A"}, queries{
			"MATCH (n {k:8}) SET n.k = 1": true,
			"MATCH (n {k:9}) SET n.k = 1": false,
			"MATCH (n {k:9}) SET n.v = 1": true,
			"CREATE (:A {k:1})":           false,
			"CREATE (:B {k:1})":           true,
		}},
		{privileges{"GRANT WRITE ON GRAPH *", "DENY CREATE ON GRAPH * NODES A"}, queries{
			"CREATE (:A)":       false,
			"CREATE (:B)":       true,
			"CREATE ()":         true,
			"MERGE (:A {k:9})":  true,
			"MERGE (:A {k:99})": false,
		}},
		{privileges{"GRANT ALL GRAPH PRIVILEGES ON GRAPH *"}, queries{
			"MATCH (n) DETACH DELETE n":        true,
			"CREATE (:A {k:1})-[:R {w:1}]->()": true,
		}},
		// Names that the database does not know yet.
		{privileges{"GRANT WRITE ON GRAPH *", "DENY NAME MANAGEMENT ON DATABASE *"}, queries{
			"CREATE (:New)": false, "MATCH (n:A) SET n:New": false, "MATCH (n:A) SET n.new = 1": false, "MATCH (n:A) SET n[$new] = 1": false,
			"MATCH (n:A) SET n += {new: 1}": false, "MATCH (a:A {k: 9}) CREATE (a)-[:NEW]->(a)": false, "CREATE (:A {k: 1})": true,
			"UNWIND ['New'] AS x CREATE (:$(x))": false, "MATCH (n:A) REMOVE n.new": true, "MATCH (n:A) REMOVE n:New": true,
			"CREATE (:A {k: 1})-[:R {w: 1}]->(:B)": true, "MATCH (n {k: 77}) SET n:New": true,
		}},
		{privileges{"GRANT CREATE ON GRAPH * NODES New", "GRANT SET PROPERTY {new} ON GRAPH * NODES A", "GRANT SET LABEL New ON GRAPH *"}, queries{
			"CREATE (:New)": false, "MATCH (n:A) SET n.new = 1": false, "MATCH (n:A) SET n:New": false,
		}},
		{privileges{"GRANT CREATE ON GRAPH * NODES *", "GRANT SET PROPERTY {*} ON GRAPH * NODES A", "GRANT SET LABEL * ON GRAPH *"}, queries{
			"CREATE (:New)": true, "MATCH (n:A) SET n.new = 1": true, "MATCH (n:A) SET n:New": true,
		}},
		{privileges{"GRANT SET PROPERTY {k} ON GRAPH * NODES A"}, queries{
			"MATCH (n {k: 9}) CALL (n) { SET n.k = 5 } IN TRANSACTIONS": true, "MATCH (n {k: 8}) CALL (n) { SET n.k = 5 } IN TRANSACTIONS": false,
			"MATCH (n {k: 9}) CALL { WITH n SET n.v = 5 }": false, "CALL { USE neo4j MATCH (n {k: 9}) SET n.k = 5 }": true, "CALL { USE neo4j MATCH (n {k: 8}) SET n.k = 5 }": false,
		}},
		// MERGE that cannot see what exists does not create it again.
		{privileges{"GRANT WRITE ON GRAPH *", "DENY READ {k} ON GRAPH * NODES A"}, queries{
			"MERGE (:A {k: 9})": false, "MERGE (:A {v: 77})": true, "MERGE (:B {k: 77})": true,
		}},
		{privileges{"GRANT WRITE ON GRAPH *", "DENY TRAVERSE ON GRAPH * NODES *"}, queries{
			"MERGE (:A)": false, "CREATE (:A)": true, "UNWIND [] AS x MERGE (:A)": true, "MERGE (n:A) ON CREATE SET n.k = 1": false,
		}},
		{privileges{"GRANT WRITE ON GRAPH *", "DENY TRAVERSE ON GRAPH * FOR (n:A) WHERE n.k > 50"}, queries{
			"MERGE (:A {k: 9})": true, "MERGE (:A {k: 40})": true, "MERGE (:A {k: 77})": false, "MERGE (:B {k: 77})": true,
			"MATCH (b:B {k: 8}) MERGE (b)-[:R]->(:A {k: 77})": false, "MATCH (b:B {k: 8}) MERGE (b)-[:R]->(:A {k: 40})": true,
		}},
		{privileges{"GRANT WRITE ON GRAPH *", "DENY TRAVERSE ON GRAPH * RELATIONSHIPS R"}, queries{
			"MATCH (a:A {k: 1}), (b:B {k: 1}) MERGE (a)-[:R]->(b)": false, "MATCH (a:A {k: 1}), (b:B {k: 1}) MERGE (a)-[:S]->(b)": true,
			"MATCH (a:A {k: 1}), (b:B {k: 1}) CREATE (a)-[:R]->(b)": true,
		}},
		{privileges{"GRANT WRITE ON GRAPH *", "DENY READ {w} ON GRAPH * RELATIONSHIPS R"}, queries{
			"MATCH (a:A {k: 1}), (b:B {k: 1}) MERGE (a)-[:R {w: 1}]->(b)": false, "MATCH (a:A {k: 1}), (b:B {k: 1}) MERGE (a)-[:R]->(b)": true,
		}},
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
			params := cypher.Params{"m": map[string]any{"k": int64(1)}, "new": "new"}
			if err := server.authorizeQueryWithParams(cs, query, params); err != nil {
				return err
			}
			_, err := server.executeQuery(cs, query, params)
			return err
		}
		setups := []string{"CREATE ROLE one", "GRANT ACCESS ON DATABASE * TO one", "GRANT MATCH {*} ON GRAPH * TO one", "GRANT NAME MANAGEMENT ON DATABASE * TO one",
			"CREATE FULLTEXT INDEX texts FOR (n:A|C) ON EACH [n.t]"}
		for _, privilege := range test.privileges {
			setups = append(setups, privilege+" TO one")
		}
		for _, setup := range setups {
			if err := run("admin", setup); err != nil {
				t.Fatalf("%s: %v", setup, err)
			}
		}
		for query, allowed := range test.queries {
			for _, setup := range []string{"MATCH (n) DETACH DELETE n", "CREATE (:A {k: 1, v: 1, t: 'a'})-[:R {w: 1}]->(:B {k: 1}), (:A:B {k: 2})-[:S]->(:C {k: 3}), (:A {k: 9}), (), (:B {k: 8}), (:C {k: 8, t: 'b'})"} {
				if err := run("admin", setup); err != nil {
					t.Fatal(err)
				}
			}
			if strings.Contains(query, "$(") {
				query = "CYPHER 25 " + query
			}
			err := run("one", query)
			if (err == nil) != allowed {
				t.Errorf("%s, %s: %v, want allowed = %v", strings.Join(test.privileges, ", "), query, err, allowed)
			} else if err != nil && boltErrorCode(err) != forbiddenCode {
				t.Errorf("%s: code of %v is %s", query, err, boltErrorCode(err))
			}
		}
		database.Close()
	}
}

// An editor writes only names that the database of the query knows. The server
// behind a remote alias decides itself about new names.
func TestEditorUsesNamesOfSelectedDatabase(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	analytics, err := manager.Get("analytics")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := analytics.Query("CREATE (:Known)"); err != nil {
		t.Fatal(err)
	}
	if err := manager.CreateRemoteAlias("elsewhere", "neo4j", "neo4j+s://127.0.0.1:1", "user", "password"); err != nil {
		t.Fatal(err)
	}
	server := NewServerWithManagerUsers(manager, "test", map[string]User{"ed": {Roles: []string{"editor"}}})
	for query, allowed := range map[string]bool{
		"USE analytics CREATE (:Known)":               true,
		"USE analytics CREATE (:Unknown)":             false,
		"USE analytics WITH 'No' AS x CREATE (:$(x))": false,
		"CREATE (:Known)":                             false,
		"CALL { USE analytics CREATE (:Known) }":      true,
		"CALL { USE analytics CREATE (:Unknown) }":    false,
		"USE missing CREATE (:Known)":                 false,
	} {
		cs := &connState{principal: "ed", roles: []string{"editor"}, database: "neo4j"}
		params := cypher.Params{}
		err := server.authorizeQueryWithParams(cs, query, params)
		if err == nil {
			_, err = server.executeQuery(cs, query, params)
		}
		if (err == nil) != allowed {
			t.Errorf("%s: %v, want allowed = %v", query, err, allowed)
		}
	}
	cs := &connState{principal: "ed", roles: []string{"editor"}, database: "neo4j"}
	if err := server.authorizeQueryWithParams(cs, "USE elsewhere CREATE (:Unknown)", cypher.Params{}); err != nil {
		t.Errorf("new name on a remote database: %v", err)
	}
}
