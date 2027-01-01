package boltserver

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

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
