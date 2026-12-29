package cypher

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The expected rows come from Neo4j 5.26.
func TestUnionInSubqueries(t *testing.T) {
	const n = "MATCH (n:N) "
	for query, want := range map[string]string{
		"CALL { RETURN 1 AS x UNION RETURN 2 AS x UNION RETURN 1 AS x } RETURN x ORDER BY x":                                               "[[1] [2]]",
		"CALL { RETURN 1 AS x UNION ALL RETURN 1 AS x } RETURN x":                                                                          "[[1] [1]]",
		"CALL { RETURN 1 AS x UNION ALL RETURN 2 AS x UNION RETURN 1 AS x } RETURN x":                                                      "error",
		"CALL { RETURN 1 AS x, 2 AS y UNION RETURN 3 AS y, 4 AS x } RETURN x, y ORDER BY x":                                                "[[1 2] [4 3]]",
		"CALL { RETURN 1 AS x UNION RETURN 2 AS y } RETURN 1 AS z":                                                                         "error",
		"CALL { CREATE (:A) UNION RETURN 1 AS x } RETURN 1 AS z":                                                                           "error",
		"CALL { RETURN 1 AS x UNION } RETURN 1 AS z":                                                                                       "error",
		"CALL { UNION RETURN 1 AS x } RETURN 1 AS z":                                                                                       "error",
		"CALL { WITH 1 AS x RETURN * UNION WITH 2 AS x RETURN * } RETURN x ORDER BY x":                                                     "[[1] [2]]",
		"CALL { CREATE (:A) UNION CREATE (:B) } MATCH (m) WHERE m:A OR m:B RETURN count(m) AS c":                                           "[[2]]",
		"CALL { CREATE (:A) UNION CREATE (:B) } RETURN 1 AS z":                                                                             "[[1]]",
		"CALL { CREATE (:A) FINISH UNION CREATE (:B) FINISH } RETURN 1 AS z":                                                               "[[1]]",
		n + "CALL { WITH n RETURN n.k AS x UNION WITH n RETURN n.k + 10 AS x } RETURN x ORDER BY x":                                        "[[1] [2] [11] [12]]",
		n + "CALL { WITH n RETURN n.k AS x UNION RETURN 7 AS x } RETURN x ORDER BY x":                                                      "[[1] [2] [7] [7]]",
		n + "CALL { WITH n RETURN n.k AS x UNION RETURN n.k AS x } RETURN x":                                                               "error",
		n + "CALL (n) { RETURN n.k AS x UNION RETURN n.k + 10 AS x } RETURN x ORDER BY x":                                                  "[[1] [2] [11] [12]]",
		n + "CALL (*) { RETURN n.k AS x UNION RETURN n.k + 10 AS x } RETURN x ORDER BY x":                                                  "[[1] [2] [11] [12]]",
		n + "CALL () { RETURN n.k AS x UNION RETURN 1 AS x } RETURN x":                                                                     "error",
		n + "CALL { MATCH (n:O) RETURN n.k AS x UNION MATCH (n:N) RETURN n.k AS x } RETURN sum(x) AS s":                                    "[[12]]",
		n + "CALL { RETURN 1 AS n UNION RETURN 2 AS n } RETURN n":                                                                          "error",
		n + "CALL (n) { MATCH (n)-[:R]->(m) RETURN m UNION MATCH (n)<-[:R]-(m) RETURN m } SET m.seen = 1 RETURN count(*) AS c":             "[[3]]",
		n + "OPTIONAL CALL (n) { MATCH (n)-[:Z]->(m) RETURN m UNION MATCH (n)-[:Y]->(m) RETURN m } RETURN n.k AS k, m ORDER BY k":          "[[1 <nil>] [2 <nil>]]",
		"UNWIND [1, 2] AS i CALL (i) { CREATE (:A) RETURN i AS o UNION RETURN 0 AS o } IN TRANSACTIONS OF 1 ROW RETURN i, o ORDER BY i, o": "[[1 0] [1 1] [2 0] [2 2]]",
		"CALL { CALL { RETURN 1 AS x UNION RETURN 2 AS x } RETURN x UNION RETURN 2 AS x } RETURN x ORDER BY x":                             "[[1] [2]]",
		"RETURN COUNT { MATCH (n:N) RETURN n UNION MATCH (n:O) RETURN n } AS c":                                                            "[[3]]",
		"RETURN COUNT { RETURN 1 AS x UNION RETURN 1 AS x } AS c":                                                                          "[[1]]",
		"RETURN COUNT { RETURN 1 AS x UNION ALL RETURN 1 AS x } AS c":                                                                      "[[2]]",
		"RETURN COUNT { MATCH (n:N) UNION ALL MATCH (n:O) } AS c":                                                                          "[[3]]",
		"RETURN COUNT { MATCH (n:N) UNION MATCH (n:O) } AS c":                                                                              "error",
		"RETURN COUNT { CREATE (n) RETURN n UNION RETURN 1 AS n } AS c":                                                                    "error",
		"RETURN EXISTS { MATCH (n:Nope) RETURN n UNION MATCH (n:N) RETURN n } AS e":                                                        "[[true]]",
		"RETURN EXISTS { MATCH (n:Nope) RETURN n UNION MATCH (n:Nope2) RETURN n } AS e":                                                    "[[false]]",
		"RETURN COLLECT { RETURN 1 AS x UNION RETURN 2 AS x } AS c":                                                                        "[[[1 2]]]",
		"RETURN COLLECT { RETURN 1 AS x, 2 AS y UNION RETURN 2 AS x, 3 AS y } AS c":                                                        "error",
		n + "WHERE EXISTS { MATCH (n)-[:R]->(m:O) RETURN m UNION MATCH (n) WHERE n.k = 9 RETURN n AS m } RETURN n.k AS k":                  "[[2]]",
		n + "RETURN COLLECT { RETURN n.k AS x UNION ALL RETURN n.k * 2 AS x } AS c ORDER BY n.k":                                           "[[[1 2]] [[2 4]]]",
		"PROFILE CALL { RETURN 1 AS x UNION RETURN 2 AS x } RETURN x ORDER BY x":                                                           "[[1] [2]]",
		"RETURN 1 AS x, 2 AS y UNION RETURN 3 AS y, 4 AS x":                                                                                "[[1 2] [4 3]]",
	} {
		g := graph.New()
		setup, err := Parse("CREATE (:N {k: 1})-[:R]->(:N {k: 2})-[:R]->(:O {k: 3})")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Exec(g, setup); err != nil {
			t.Fatal(err)
		}
		got := "error"
		parsed, err := Parse(query)
		if err == nil {
			var result *Result
			if result, err = Exec(g, parsed); err == nil {
				got = fmt.Sprint(result.WireRows())
			}
		}
		if got != want {
			t.Errorf("%s: %s (%v), want %s", query, got, err, want)
		}
	}
}

func TestUnionInSubqueryIsVisibleToQueryAnalysis(t *testing.T) {
	parse := func(query string) *Query {
		q, err := Parse(query)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return q
	}
	if q := parse("CALL { RETURN 1 AS x UNION CREATE (:New {p: 1}) RETURN 1 AS x } RETURN x"); !HasWrite(q) {
		t.Error("a write in the second part is not a write")
	} else if tokens := WriteTokens(q); fmt.Sprint(tokens.Labels, tokens.Properties) != "[New] [p]" {
		t.Errorf("tokens: %v %v", tokens.Labels, tokens.Properties)
	}
	if !HasLoadCSV(parse("CALL { RETURN 1 AS x UNION LOAD CSV FROM 'file:///a' AS x RETURN x } RETURN x")) {
		t.Error("LOAD CSV in the second part is not found")
	}
	if SafeForAuthorizationPreflight(parse("CALL { RETURN 1 AS x UNION LOAD CSV FROM 'file:///a' AS x RETURN x } RETURN x")) {
		t.Error("LOAD CSV in the second part is safe for a preflight")
	}
	if !callsSchemaOrDBMSProcedure(parse("CALL { RETURN 1 AS x UNION CALL dbms.components() YIELD name RETURN 1 AS x } RETURN x")) {
		t.Error("a schema procedure in the second part is not found")
	}
	if !HasPreflightSafeWriteProcedure(parse("CALL { RETURN 1 AS id UNION CALL db.createNode('L', 'n') YIELD id RETURN id } RETURN id")) {
		t.Error("a write procedure in the second part is not found")
	}
}
