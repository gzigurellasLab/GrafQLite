package boltserver

import (
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

func accessFiltersOf(server *Server, user *connState, params cypher.Params) (cypher.EntityAccessFilter, cypher.EntityPropertyAccessFilter, error) {
	params = maps.Clone(params)
	if params == nil {
		params = cypher.Params{}
	}
	err := server.setAccessFilters(user, "neo4j", params)
	entities, _ := params[cypher.EntityAccessFilterParam].(cypher.EntityAccessFilter)
	properties, _ := params[cypher.EntityPropertyAccessFilterParam].(cypher.EntityPropertyAccessFilter)
	return entities, properties, err
}

// wantNothing checks that a user can run a query and finds nothing.
func wantNothing(t *testing.T, server *Server, user *connState, query string) {
	t.Helper()
	params := cypher.Params{}
	if err := server.authorizeQueryWithParams(user, query, params); err != nil {
		t.Errorf("%s: %v", query, err)
		return
	}
	if result, err := server.executeQuery(user, query, params); err != nil || len(result.Rows) != 0 {
		t.Errorf("%s: got %v, %v", query, result, err)
	}
}

func TestReadPrivilegesDecideWhatExists(t *testing.T) {
	for _, test := range []struct {
		name       string
		privileges []string
		nodes      string
		paths      string // the sums of r.w, for each length
	}{
		{"none", nil, "[]", "[]"},
		{"the other kind", []string{"GRANT TRAVERSE ON GRAPH * RELATIONSHIPS * TO low"}, "[]", "[]"},
		{"properties only", []string{"GRANT READ {*} ON GRAPH * TO low"}, "[]", "[]"},
		{"all elements", []string{"GRANT MATCH {*} ON GRAPH * TO low"}, "[1 2 3]", "[1 3 2 3]"},
		{"all nodes", []string{"GRANT MATCH {*} ON GRAPH * NODES * TO low"}, "[1 2 3]", "[]"},
		{"through PUBLIC", []string{"GRANT MATCH {*} ON GRAPH * TO PUBLIC"}, "[1 2 3]", "[1 3 2 3]"},
		{"one property", []string{"GRANT TRAVERSE ON GRAPH * TO low", "GRANT READ {id} ON GRAPH * NODES A TO low"}, "[1 <nil> <nil>]", "[1 0 2 0]"},
		{"no grant for the rest", []string{"DENY TRAVERSE ON GRAPH * FOR (n:A) WHERE n.id = 7 TO low"}, "[]", "[]"},
		{"denied", []string{"GRANT MATCH {*} ON GRAPH * TO low", "DENY TRAVERSE ON GRAPH * NODES A TO low"}, "[2 3]", "[1 2]"},
		{"denied for PUBLIC", []string{"GRANT MATCH {*} ON GRAPH * TO low", "DENY TRAVERSE ON GRAPH * NODES A TO PUBLIC"}, "[2 3]", "[1 2]"},
		{"denied property for PUBLIC", []string{"GRANT MATCH {*} ON GRAPH * TO low", "DENY READ {id} ON GRAPH * NODES A TO PUBLIC"}, "[<nil> 2 3]", "[1 3 2 3]"},
		{"everything denied", []string{"GRANT MATCH {*} ON GRAPH * TO low", "DENY TRAVERSE ON GRAPH * TO low"}, "[]", "[]"},
		{"hidden node in a path", []string{"GRANT MATCH {*} ON GRAPH * TO low", "DENY TRAVERSE ON GRAPH * FOR (n) WHERE n.id = 2 TO low"}, "[1 3]", "[]"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, run := roleServer(t)
			for _, command := range append([]string{
				"CREATE (:A {id: 1})-[:R {w: 1}]->({id: 2})-[:R {w: 2}]->(:B {id: 3})",
				"CREATE ROLE low",
				"CREATE USER cat SET PASSWORD 'password' CHANGE NOT REQUIRED",
				"GRANT ROLE low TO cat",
			}, test.privileges...) {
				run(command)
			}
			rows := func(query string) string { return fmt.Sprint(run("cat> " + query)) }
			if got := rows("MATCH (n) WITH n.id AS id ORDER BY elementId(n) RETURN id"); got != test.nodes {
				t.Errorf("nodes: got %s, want %s", got, test.nodes)
			}
			if got := rows("MATCH (:!X)-[r*]->() UNWIND r AS one WITH r, sum(one.w) AS w WITH size(r) AS length, sum(w) AS w RETURN length, w ORDER BY length"); got != test.paths {
				t.Errorf("paths: got %s, want %s", got, test.paths)
			}
			if test.nodes == "[]" {
				if got := rows("RETURN COUNT {()}, EXISTS {(:A)}"); got != "[0 false]" {
					t.Errorf("subqueries: got %s", got)
				}
			}
		})
	}
}

// A hidden property is null and a hidden node does not exist, however a query
// reaches them.
func TestReadPrivilegesReachEveryExpression(t *testing.T) {
	_, run := roleServer(t)
	for _, command := range []string{
		"CREATE (:A {id: 1, secret: 1})-[:R {w: 1, secret: 1}]->(:B {id: 2, secret: 2})-[:R]->(:Hidden {id: 3})",
		"CREATE ROLE low",
		"CREATE USER cat SET PASSWORD 'password' CHANGE NOT REQUIRED",
		"GRANT ROLE low TO cat",
		"GRANT MATCH {*} ON GRAPH * TO low",
		"DENY READ {secret} ON GRAPH * TO low",
		"DENY TRAVERSE ON GRAPH * NODES Hidden TO low",
	} {
		run(command)
	}
	for query, want := range map[string]string{
		"MATCH (n:A) RETURN n.secret":                                                             "[<nil>]",
		"MATCH (n:A) RETURN n['sec' + 'ret']":                                                     "[<nil>]",
		"MATCH (n:A) WITH n AS m RETURN m.secret":                                                 "[<nil>]",
		"MATCH (n:A) RETURN n {.secret, .id}":                                                     "[map[id:1 secret:<nil>]]",
		"MATCH (n:A) RETURN n {.*}":                                                               "[map[id:1]]",
		"MATCH (n:A) RETURN properties(n)":                                                        "[map[id:1]]",
		"MATCH (n:A {secret: 1}) RETURN n.id":                                                     "[]",
		"MATCH (n:A WHERE n.secret = 1) RETURN n.id":                                              "[]",
		"MATCH ()-[r:R WHERE r.secret = 1]->() RETURN r.w":                                        "[]",
		"MATCH ((a WHERE a.secret = 1)-[:R]->()){1,2} RETURN count(*)":                            "[0]",
		"MATCH (a:A) WHERE (a)-[:R {secret: 1}]->() RETURN a.id":                                  "[]",
		"MATCH p = (:A)-[:R]->() RETURN nodes(p)[0].secret, relationships(p)[0].secret":           "[<nil> <nil>]",
		"MATCH (a:A) RETURN [(a)-[r]->(b) | [r.secret, b.secret, b.id]]":                          "[[[<nil> <nil> 2]]]",
		"MATCH (n:A) RETURN n.secret AS x UNION ALL MATCH (n:B) RETURN n.secret AS x":             "[<nil> <nil>]",
		"CYPHER 25 MATCH (n:A) RETURN n UNION MATCH (n:B) RETURN n NEXT RETURN collect(n.secret)": "[[]]",
		"CYPHER 25 MATCH (n:A) LET m = n RETURN m.secret":                                         "[<nil>]",
		"CYPHER 25 MATCH (n:A) FOR m IN [n] RETURN m.secret":                                      "[<nil>]",
		"RETURN EXISTS {(:Hidden)}, COUNT {(:Hidden)}, COLLECT {MATCH (h:Hidden) RETURN h.id}":    "[false 0 []]",
		"MATCH (b:B) RETURN EXISTS {(b)-[:R]->()}, COUNT {(b)--()}, [(b)-->(c) | c.id]":           "[false 1 []]",
		"MATCH (b:B) OPTIONAL MATCH (b)-->(c) RETURN c":                                           "[<nil>]",
	} {
		if got := fmt.Sprint(run("cat> " + query)); got != want {
			t.Errorf("%s: got %s, want %s", query, got, want)
		}
	}
}

func TestProceduresShowOnlyWhatIsVisible(t *testing.T) {
	_, run := roleServer(t)
	for _, command := range []string{
		"CREATE (:A {id: 1, t: 'x', v: [1.0, 0.0]})-[:R {id: 1, t: 'x', v: [1.0, 0.0]}]->(:B {id: 2, t: 'x', s: 'x', v: [1.0, 0.1]})-[:S {id: 2, t: 'x', v: [1.0, 0.1]}]->(:A:B {id: 3, t: 'x', v: [0.0, 1.0]}), (:A {id: 4, t: 'x'})",
		"CREATE FULLTEXT INDEX nodeTexts FOR (n:A|B) ON EACH [n.t, n.s]",
		"CREATE FULLTEXT INDEX relTexts FOR ()-[r:R|S]-() ON EACH [r.t]",
		"CREATE VECTOR INDEX nodeVectors FOR (n:A|B) ON n.v WITH [n.id] OPTIONS {indexConfig: {`vector.dimensions`: 2, `vector.similarity_function`: 'cosine'}}",
		"CREATE VECTOR INDEX relVectors FOR ()-[r:R|S]-() ON r.v OPTIONS {indexConfig: {`vector.dimensions`: 2, `vector.similarity_function`: 'cosine'}}",
		"CREATE USER cat SET PASSWORD 'password' CHANGE NOT REQUIRED",
	} {
		run(command)
	}
	queries := []string{
		"CALL db.labels() YIELD label RETURN collect(label)",
		"CALL db.relationshipTypes() YIELD relationshipType AS t RETURN collect(t)",
		"CALL db.schema.visualization() YIELD nodes, relationships RETURN [n IN nodes | n.name], [r IN relationships | r.name]",
		"CALL db.schema.nodeTypeProperties() YIELD nodeType, propertyName WITH nodeType + propertyName AS x ORDER BY x RETURN collect(x)",
		"CALL db.schema.relTypeProperties() YIELD relType, propertyName WITH relType + propertyName AS x ORDER BY x RETURN collect(x)",
		"CALL db.index.fulltext.queryNodes('nodeTexts', 'x') YIELD node RETURN count(node)",
		"CALL db.index.fulltext.queryRelationships('relTexts', 'x') YIELD relationship RETURN count(relationship)",
		"CALL db.index.vector.queryNodes('nodeVectors', 1, [1.0, 0.1]) YIELD node RETURN collect(labels(node))",
		"CALL db.index.vector.queryRelationships('relVectors', 1, [1.0, 0.1]) YIELD relationship RETURN collect(type(relationship))",
		"CYPHER 25 MATCH (n:A|B) SEARCH n IN (VECTOR INDEX nodeVectors FOR [1.0, 0.1] LIMIT 1) RETURN collect(labels(n))",
	}
	everything := []string{"[A B]", "[R S]", "[A B] [R S S]", "[:`A`:`B`id :`A`:`B`t :`A`:`B`v :`A`id :`A`t :`A`v :`B`id :`B`s :`B`t :`B`v]",
		"[:`R`id :`R`t :`R`v :`S`id :`S`t :`S`v]", "4", "2", "[[B]]", "[S]", "[[B]]"}
	for _, test := range []struct {
		name       string
		privileges []string
		want       []string
	}{
		{"none", nil, []string{"[]", "[]", "[] []", "[]", "[]", "0", "0", "[]", "[]", "[]"}},
		{"everything", []string{"GRANT MATCH {*} ON GRAPH * TO low"}, everything},
		{"boosted", []string{"GRANT EXECUTE BOOSTED PROCEDURE * ON DBMS TO low"},
			append(slices.Clone(everything[:7]), "[[B]]", "[S]", "[]")},
		{"one label and type", []string{"GRANT MATCH {*} ON GRAPH * NODES A TO low", "GRANT MATCH {*} ON GRAPH * RELATIONSHIPS S TO low"},
			[]string{"[A]", "[S]", "[A] []", "[:`A`:`B`id :`A`:`B`t :`A`:`B`v :`A`id :`A`t :`A`v]", "[]", "3", "0", "[[A]]", "[]", "[[A]]"}},
		{"denied label", []string{"GRANT MATCH {*} ON GRAPH * TO low", "DENY TRAVERSE ON GRAPH * NODES B TO PUBLIC"},
			[]string{"[A]", "[R S]", "[A] []", "[:`A`id :`A`t :`A`v]", "[]", "2", "0", "[[A]]", "[]", "[[A]]"}},
		// An index has hits in any of its properties, so all must be readable.
		{"denied property", []string{"GRANT MATCH {*} ON GRAPH * TO low", "DENY READ {s, id} ON GRAPH * NODES B TO low"},
			[]string{"[A B]", "[R S]", "[A B] [R S S]", "[:`A`:`B`t :`A`:`B`v :`A`id :`A`t :`A`v :`B`t :`B`v]",
				everything[4], "2", "2", "[[A]]", "[S]", "[[A]]"}},
		{"some nodes of a label", []string{"GRANT MATCH {*} ON GRAPH * FOR (n:A) WHERE n.id = 4 TO low"},
			[]string{"[A]", "[]", "[A] []", "[:`A`id :`A`t]", "[]", "1", "0", "[]", "[]", "[]"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			run("CREATE OR REPLACE ROLE low")
			run("GRANT ROLE low TO cat")
			for _, privilege := range test.privileges {
				run(privilege)
			}
			defer run("REVOKE DENY TRAVERSE ON GRAPH * NODES B FROM PUBLIC")
			for i, query := range queries {
				if got := fmt.Sprint(run("cat> " + query)); got != "["+test.want[i]+"]" {
					t.Errorf("%s:\n got %s\nwant [%s]", query, got, test.want[i])
				}
			}
		})
	}
}
