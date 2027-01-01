package cypher

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestNextAfterUnionInSubquery(t *testing.T) {
	const two = "UNWIND [10, 20] AS o "
	for query, want := range map[string]string{
		"CALL () { RETURN 1 AS x UNION RETURN 2 AS x NEXT RETURN x + 1 AS y } RETURN y":                                                          "[[2] [3]]",
		two + "CALL (o) { RETURN o AS x UNION RETURN 2 AS x NEXT RETURN x + o AS y } RETURN o, y":                                                "[[10 20] [10 12] [20 40] [20 22]]",
		two + "CALL (*) { RETURN o AS x UNION ALL RETURN 2 AS x NEXT RETURN x + o AS y UNION RETURN o AS y } RETURN o, y":                        "[[10 20] [10 12] [10 10] [20 40] [20 22] [20 20]]",
		two + "CALL (o) { RETURN o AS x NEXT RETURN x AS y UNION RETURN 5 AS y NEXT RETURN sum(y) AS z } RETURN o, z":                            "[[10 15] [20 25]]",
		two + "CALL (o) { UNWIND [1, 2] AS x RETURN x NEXT RETURN sum(x) AS y UNION RETURN count(*) AS y NEXT RETURN sum(y) + o AS z } RETURN z": "[[15] [25]]",
		two + "CALL (o) { RETURN 1 AS x UNION RETURN 2 AS x NEXT WHEN x = 1 THEN RETURN o AS y ELSE RETURN x AS y } RETURN o, y":                 "[[10 10] [10 2] [20 20] [20 2]]",
		two + "RETURN COUNT { RETURN o AS x UNION RETURN 10 AS x NEXT UNWIND [x, 1] AS y RETURN y } AS c":                                        "[[2] [4]]",
		two + "RETURN EXISTS { RETURN o AS x UNION RETURN 10 AS x NEXT FILTER x > 15 RETURN x } AS c":                                            "[[false] [true]]",
		"RETURN COLLECT { RETURN 1 AS x NEXT RETURN 2 AS x UNION RETURN 3 AS x NEXT RETURN x + 1 AS x UNION RETURN 9 AS x } AS c":                "[[[3 4 9]]]",
		"CALL () { CREATE (n {id: 1}) RETURN n UNION CREATE (n {id: 2}) RETURN n NEXT SET n.v = 3 } MATCH (n) RETURN n.id, n.v":                  "[[1 3] [2 3]]",
		"CALL () { UNWIND [] AS x RETURN x UNION UNWIND [] AS x RETURN x NEXT RETURN count(*) AS c UNION RETURN 7 AS c } RETURN c":               "[[0]]",
	} {
		if got := fmt.Sprint(run(t, graph.New(), "CYPHER 25 "+query).Rows); got != want {
			t.Errorf("%s: %s, want %s", query, got, want)
		}
	}
	for query, want := range map[string]string{
		"CALL { RETURN 1 AS x UNION RETURN 2 AS x NEXT RETURN x } RETURN x":                                       "Not possible to enclose NEXT in 'CALL { ... }'. Use 'CALL () { ... }' instead.",
		"CALL () { RETURN 1 AS x UNION RETURN 2 AS y NEXT RETURN 1 AS x } RETURN x":                               "same return column names",
		"CALL () { RETURN 1 AS x UNION RETURN 2 AS x NEXT RETURN q } RETURN 1":                                    "Variable `q` not defined",
		"CALL () { RETURN 1 AS x, 2 AS q UNION RETURN 2 AS x, 3 AS q NEXT RETURN x NEXT RETURN q AS y } RETURN y": "Variable `q` not defined",
	} {
		if err := runErr(t, graph.New(), "CYPHER 25 "+query); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %s", query, err, want)
		}
	}
}

func TestNextBetweenUnions(t *testing.T) {
	for query, want := range map[string]string{
		"RETURN 1 AS x UNION RETURN 2 AS x NEXT RETURN x * 10 AS x UNION RETURN 5 AS x":                                                "[[10] [20] [5]]",
		"RETURN 1 AS x UNION RETURN 2 AS x NEXT RETURN x * 10 AS x UNION RETURN 5 AS x NEXT RETURN x + 1 AS y UNION ALL RETURN x AS y": "[[11] [21] [6] [10] [20] [5]]",
		"RETURN 1 AS x NEXT RETURN x + 1 AS x UNION RETURN 9 AS x NEXT RETURN x * 2 AS x UNION RETURN x AS x":                          "[[4] [18] [2] [9]]",
		"RETURN 5 AS x NEXT RETURN x AS a UNION RETURN 2 AS a NEXT RETURN * ORDER BY a":                                                "[[2] [5]]",
		"RETURN 5 AS x NEXT RETURN x AS a, 1 AS b UNION RETURN 2 AS a, x AS b NEXT RETURN sum(a) AS a, sum(b) AS b":                    "[[7 6]]",
		"RETURN 1 AS a NEXT RETURN 2 AS b UNION RETURN 3 AS b NEXT RETURN 4 AS c UNION RETURN b AS c":                                  "[[4] [2] [3]]",
	} {
		if got := fmt.Sprint(run(t, graph.New(), "CYPHER 25 "+query).Rows); got != want {
			t.Errorf("%s: %s, want %s", query, got, want)
		}
	}
}

func TestVariablesThatNextHidesBesideUnion(t *testing.T) {
	const query = "CYPHER 25 RETURN 5 AS x NEXT RETURN x AS a UNION RETURN 2 AS a NEXT RETURN x"
	if err := runErr(t, graph.New(), query); err == nil || !strings.Contains(err.Error(), "Variable `x` not defined") {
		t.Errorf("%v", err)
	}
}

func TestReturnStarInUnionOfSubquery(t *testing.T) {
	g := graph.New()
	run(t, g, "CREATE (a:A {id: 1})-[:R]->(:B {id: 2}), (a)<-[:R]-(:B {id: 3})")
	for query, want := range map[string]string{
		"UNWIND [10, 20] AS o CALL (o) { WITH 2 AS x RETURN * UNION WITH o + 1 AS x RETURN * } RETURN o, x":                "[[10 2] [10 11] [20 2] [20 21]]",
		"UNWIND [10, 20] AS o CALL (o) { WITH 2 AS x RETURN *, 3 AS z UNION RETURN 1 AS z, o AS x } RETURN o, x, z":        "[[10 2 3] [10 10 1] [20 2 3] [20 20 1]]",
		"MATCH (a:A) CALL (a) { MATCH (a)-->(b) RETURN * UNION MATCH (a)<--(b) RETURN b } RETURN a.id, b.id":               "[[1 2] [1 3]]",
		"MATCH (a:A) RETURN COUNT { MATCH (a)-->(b) RETURN * UNION MATCH (b:B) RETURN * } AS c":                            "[[2]]",
		"UNWIND [10] AS o RETURN COUNT { UNWIND [1, 2] AS o RETURN * UNION RETURN 1 AS o } AS c":                           "[[2]]",
		"CYPHER 25 UNWIND [10] AS o CALL (o) { WITH 2 AS x RETURN * UNION RETURN 1 AS x NEXT RETURN x + o AS y } RETURN y": "[[12] [11]]",
	} {
		if got := fmt.Sprint(run(t, g, query).Rows); got != want {
			t.Errorf("%s: %s, want %s", query, got, want)
		}
	}
	for _, query := range []string{
		"UNWIND [10] AS o CALL (o) { WITH 2 AS x RETURN * UNION RETURN 1 AS y } RETURN o",
		"MATCH (a:A) RETURN COUNT { MATCH (a)-->(b) RETURN * UNION MATCH (c:B) RETURN * } AS c",
	} {
		if err := runErr(t, graph.New(), query); err == nil || !strings.Contains(err.Error(), "same return column names") {
			t.Errorf("%s: %v", query, err)
		}
	}
}

func TestNextAfterQueryWithoutResult(t *testing.T) {
	const two = "UNWIND [1, 2] AS s "
	for query, want := range map[string]string{
		two + "CREATE (:A) NEXT RETURN 1 AS a":                                                                          "[[1]]",
		"UNWIND [] AS s CREATE (:A) NEXT RETURN 1 AS a":                                                                 "[[1]]",
		two + "FINISH NEXT RETURN 1 AS a":                                                                               "[[1]]",
		two + "CALL (s) { CREATE (:A) } NEXT RETURN 1 AS a":                                                             "[[1]]",
		two + "RETURN s NEXT CREATE (:A) NEXT RETURN count(*) AS a":                                                     "[[1]]",
		two + "RETURN s NEXT WHEN s = 1 THEN CREATE (:A) ELSE CREATE (:A) NEXT RETURN count(*) AS a":                    "[[1]]",
		"UNWIND [] AS s RETURN s NEXT WHEN s = 1 THEN CREATE (:A) ELSE CREATE (:A) NEXT RETURN count(*) AS a":           "[[1]]",
		two + "CREATE (:A) UNION " + two + "CREATE (:A) NEXT RETURN 1 AS a":                                             "[[1]]",
		"{ " + two + "CREATE (:A) } UNION { " + two + "CREATE (:A) } NEXT RETURN 1 AS a":                                "[[1]]",
		two + "CALL (s) { UNWIND [1, 2] AS q CREATE (:A) NEXT RETURN s AS a } RETURN s, a":                              "[[1 1] [2 2]]",
		two + "CREATE (:A {s: s}) NEXT MATCH (n:A) RETURN sum(n.s) AS a":                                                "[[3]]",
		two + "CREATE (:A {s: s}) NEXT MATCH (n:A) RETURN n.s AS a UNION RETURN 9 AS a NEXT RETURN sum(a) AS a":         "[[12]]",
		two + "CREATE (:A {s: s}) NEXT { MATCH (n:A) SET n.t = 1 } NEXT MATCH (n:A) DELETE n NEXT RETURN count(*) AS a": "[[1]]",
	} {
		if got := fmt.Sprint(run(t, graph.New(), "CYPHER 25 "+query).Rows); got != want {
			t.Errorf("%s: %s, want %s", query, got, want)
		}
	}
	if err := runErr(t, graph.New(), "CYPHER 25 CREATE (n) NEXT RETURN n"); err == nil || !strings.Contains(err.Error(), "Variable `n` not defined") {
		t.Errorf("%v", err)
	}
}
