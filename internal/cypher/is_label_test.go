package cypher

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The expected values come from Neo4j 5.26.
func TestIsBeforeLabels(t *testing.T) {
	for query, want := range map[string]string{
		"MATCH (n IS A) RETURN count(n)":                                      "[[2]]",
		"MATCH (IS A) RETURN count(*)":                                        "[[2]]",
		"MATCH (n IS (A|B)&!B {k: 1} WHERE n.k > 0) RETURN count(n)":          "[[1]]",
		"MATCH (n IS $any(['A'])) RETURN count(n)":                            "[[2]]",
		"MATCH (n IS $('A')) RETURN count(n)":                                 "[[2]]",
		"MATCH (is IS IS) RETURN count(*)":                                    "[[1]]",
		"MATCH (is:A) RETURN count(*)":                                        "[[2]]",
		"MATCH (is {k: 1}) RETURN count(*)":                                   "[[1]]",
		"MATCH ()-[r IS R|S]->() RETURN count(r)":                             "[[2]]",
		"MATCH ()-[IS R]->() RETURN count(*)":                                 "[[1]]",
		"MATCH ()-[is]->() RETURN count(*)":                                   "[[2]]",
		"MATCH ()-[r IS R*1..2]->() RETURN count(r)":                          "[[1]]",
		"MATCH (n) RETURN n IS A ORDER BY n.k":                                "[[true] [false] [true] [false]]",
		"MATCH (n) RETURN n IS A IS NOT NULL AND n IS !B ORDER BY n.k":        "[[true] [false] [false] [true]]",
		"MATCH (n) RETURN {a: n IS `NULL`} ORDER BY n.k LIMIT 1":              "[[map[a:false]]]",
		"MATCH (n) WHERE (n IS A)-[IS R]->() RETURN count(n)":                 "[[1]]",
		"MATCH (n) RETURN size([(n IS A)-[IS R]->(m) | m]) ORDER BY n.k":      "[[1] [0] [0] [0]]",
		"RETURN COUNT { (n IS A) }":                                           "[[2]]",
		"RETURN null IS A":                                                    "[[<nil>]]",
		"RETURN 1 IS NULL, 1 IS NOT NULL, 1 IS TYPED INTEGER, 1 IS :: STRING": "[[false true true false]]",
		"RETURN 'a' IS NORMALIZED, 'a' IS NFC NORMALIZED":                     "[[true true]]",
		"CREATE (n IS X&Y) RETURN size(labels(n))":                            "[[2]]",
		"CREATE (n IS $('X') {k: 7})-[r IS T]->(IS Y) RETURN n:X, type(r)":    "[[true T]]",
		"MERGE (n IS X)-[r IS T]->() RETURN labels(n), type(r)":               "[[[X] T]]",
		"INSERT (n IS X&Y)-[r IS T]->() RETURN size(labels(n)), type(r)":      "[[2 T]]",
		"INSERT (n:X)-[IS T]->(IS Y) RETURN labels(n)":                        "[[[X]]]",
		"MATCH (n:A {k: 1}) SET n IS X, n.k = 9 RETURN n:X, n.k":              "[[true 9]]",
		"MATCH (n:A {k: 1}) SET n IS $('X') RETURN n:X":                       "[[true]]",
		"MATCH (n:A {k: 1}) REMOVE n IS A RETURN labels(n)":                   "[[[]]]",
		"MATCH (n:A {k: 1}) REMOVE n IS $('A') RETURN labels(n)":              "[[[]]]",

		"MATCH (n IS A:B) RETURN n":                    "error",
		"MATCH (n) RETURN n IS A:B":                    "error",
		"MATCH (n:A IS B) RETURN n":                    "error",
		"CREATE (n IS X:Y)":                            "error",
		"CREATE (n IS X|Y)":                            "error",
		"INSERT (n IS X:Y)":                            "error",
		"INSERT (n IS X|Y)":                            "error",
		"MATCH (n) SET n IS X IS Y":                    "error",
		"MATCH (n) SET n IS X:Y":                       "error",
		"MATCH (n) REMOVE n IS A IS B":                 "error",
		"MATCH (n) REMOVE n RETURN n":                  "error",
		"MATCH (n) REMOVE n":                           "error",
		"MATCH (n) RETURN n IS $('A')":                 "error",
		"MATCH (n) RETURN CASE n WHEN IS A THEN 1 END": "error",
	} {
		g := graph.New()
		if _, err := Exec(g, mustParse(t, "CREATE (:A {k:1})-[:R]->(:B {k:2})-[:S]->(:A:B {k:3}), (:IS {k:4})")); err != nil {
			t.Fatal(err)
		}
		parsed, err := Parse(query)
		var result *Result
		if err == nil {
			result, err = Exec(g, parsed)
		}
		got := "error"
		if err == nil {
			got = fmt.Sprint(result.Rows)
		}
		if got != want {
			t.Errorf("%s = %s (%v), want %s", query, got, err, want)
		}
	}
}
