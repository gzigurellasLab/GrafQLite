package cypher

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// Neo4j 2026.11 returns these rows: a node is the same one everywhere in a
// query, whatever clause changes it.
func TestRowsSeeLaterChangesOfTheirEntities(t *testing.T) {
	const count = "MERGE (s:Sum) SET s.n = coalesce(s.n, 0) + 1 RETURN "
	filters := map[string]Params{
		"without a user": nil,
		"for a user": {EntityPropertyAccessFilterParam: EntityPropertyAccessFilter(func(_ string, _ any, key string, _ *graph.Graph) (bool, error) {
			return key != "secret", nil
		})},
	}
	for name, params := range filters {
		for query, want := range map[string]string{
			"UNWIND [1, 2, 3] AS i CALL (i) { " + count + "s } RETURN s.n":                                          "[[3] [3] [3]]",
			"UNWIND [1, 2, 3] AS i CALL (i) { " + count + "s UNION " + count + "s } RETURN s.n":                     "[[6] [6] [6]]",
			"UNWIND [1, 2, 3] AS i CALL (i) { " + count + "[s] AS l } RETURN l[0].n":                                "[[3] [3] [3]]",
			"UNWIND [1, 2, 3] AS i CALL (i) { " + count + "s } IN TRANSACTIONS OF 2 ROWS RETURN s.n":                "[[3] [3] [3]]",
			"UNWIND [1, 2, 3] AS i CALL (i) { " + count + "s } IN 2 CONCURRENT TRANSACTIONS RETURN s.n":             "[[3] [3] [3]]",
			"MATCH (a:A) CALL (a) { SET a.n = 5 } IN TRANSACTIONS RETURN a.n":                                       "[[5]]",
			"MATCH p = (a:A)-[r]->() CALL (r) { SET r.n = 5 } IN TRANSACTIONS RETURN [x IN relationships(p) | x.n]": "[[[5]]]",
			"MATCH (a:A) CALL (a) { DETACH DELETE a } IN TRANSACTIONS RETURN a.n, count(a)":                         "[[<nil> 1]]",
			"MATCH (a:A) RETURN a NEXT MATCH (b:A) SET b.n = 5 RETURN a.n":                                          "[[5]]",
			"MATCH (a:A) WITH COLLECT { MATCH (b:A) RETURN b } AS l, a SET a.n = 5 RETURN l[0].n":                   "[[5]]",
			"WHEN true THEN MATCH (a:A) RETURN a NEXT MATCH (b:A) SET b.n = 5 RETURN a.n":                           "[[5]]",
		} {
			g := graph.New()
			run(t, g, "CREATE (:A {n: 1, secret: 7})-[:R {n: 1, secret: 7}]->(:B)")
			result, err := ExecParams(g, mustParse(t, "CYPHER 25 "+query), params)
			if err != nil {
				t.Errorf("%s, %s: %v", query, name, err)
			} else if got := fmt.Sprint(result.Rows); got != want {
				t.Errorf("%s, %s = %s, want %s", query, name, got, want)
			}
		}
	}
	const deleteOnce = "MATCH (a:A) UNWIND [1, 2] AS i CALL (a, i) { WHEN i = 1 THEN DETACH DELETE a ELSE "
	for update, want := range map[string]string{
		"SET a.n = 5":           "",
		"SET a += {n: 5}":       "",
		"SET a = {n: 5}":        "",
		"REMOVE a.n":            "",
		"DETACH DELETE a":       "",
		"SET a:B":               "cypher: Unable to load NODE 0. (Transactions committed: 1)",
		"REMOVE a:A":            "cypher: Unable to load NODE 0. (Transactions committed: 1)",
		"CREATE (a)-[:R]->(:B)": "cypher: Unable to load NODE 0. (Transactions committed: 1)",
		"CREATE (:B)-[:R]->(a)": "cypher: Unable to load NODE 0. (Transactions committed: 1)",
	} {
		g := graph.New()
		run(t, g, "CREATE (:A {n: 1})")
		_, err := Exec(g, mustParse(t, "CYPHER 25 "+deleteOnce+update+" } IN TRANSACTIONS OF 1 ROW"))
		if err == nil && want != "" || err != nil && err.Error() != want {
			t.Errorf("%s of a node that an earlier transaction deleted: error %v, want %q", update, err, want)
		}
		if got := run(t, g, "MATCH (n) RETURN count(n)").Rows[0][0]; got != int64(0) {
			t.Errorf("%s of a node that an earlier transaction deleted leaves %v nodes", update, got)
		}
	}
	for _, query := range []string{
		"MATCH (a:A) CALL (a) { RETURN a AS b } RETURN b",
		"MATCH (a:A) CALL (a) { RETURN a AS b } IN TRANSACTIONS RETURN b",
		"MATCH (a:A) RETURN a AS b NEXT RETURN b",
		"MATCH (a:A) RETURN a AS b NEXT RETURN {k: properties(b).secret, l: b.secret, m: b{.*}, n: b} AS b",
		"RETURN COLLECT { MATCH (a:A) RETURN a } AS b",
		"WHEN true THEN MATCH (a:A) RETURN a AS b",
		"WHEN true THEN MATCH (a:A) RETURN a AS b UNION MATCH (a:A) RETURN a AS b",
		"CALL () { MATCH (a:A) RETURN a UNION MATCH (a:A) RETURN a } RETURN a",
	} {
		g := graph.New()
		run(t, g, "CREATE (:A {n: 1, secret: 7})")
		result, err := ExecParams(g, mustParse(t, "CYPHER 25 "+query), filters["for a user"])
		if err != nil {
			t.Errorf("%s: %v", query, err)
			continue
		}
		if value := result.WireRows()[0][0]; containsSecret(value) {
			t.Errorf("%s returns the hidden property: %#v", query, value)
		}
	}
}

func containsSecret(value any) bool {
	switch value := value.(type) {
	case *graph.Node:
		return containsSecret(map[string]any(value.Props))
	case []any:
		for _, item := range value {
			if containsSecret(item) {
				return true
			}
		}
	case map[string]any:
		for _, item := range value {
			if item == int64(7) || containsSecret(item) {
				return true
			}
		}
	}
	return false
}
