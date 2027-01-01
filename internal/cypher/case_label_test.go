package cypher

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestLabelTestsInCase(t *testing.T) {
	g := graph.New()
	run(t, g, `CREATE (:A {id: 1}), (:A:B {id: 2}), (:B {id: 3}), ({id: 4}), (:NOT:TYPED {id: 5})`)
	for test, want := range map[string]string{
		":A":              "[1 2]",
		": A":             "[1 2]",
		":A&B":            "[2]",
		":A:B":            "[2]",
		":(A|B)":          "[1 2 3]",
		":!A":             "[3 4 5]",
		":%":              "[1 2 3 5]",
		":$('B')":         "[2 3]",
		":A, IS B":        "[1 2 3]",
		"IS A":            "[1 2]",
		"IS `A`":          "[1 2]",
		"IS A|B":          "[1 2 3]",
		"IS %":            "[1 2 3 5]",
		"IS (A|B)":        "[1 2 3]",
		"IS NOT A":        "[3 4 5]",
		"IS NOT (A|B)":    "[4 5]",
		"IS LABELED A":    "[1 2]",
		"IS NOT":          "[5]",
		"IS NOT NOT":      "[1 2 3 4]",
		"IS TYPED":        "[5]",
		"IS NOT TYPED":    "[1 2 3 4]",
		"IS LABELED":      "[]",
		"IS NFC":          "[]",
		"IS THEN":         "[]",
		"IS NULL":         "[]",
		"IS TYPED NODE":   "[1 2 3 4 5]",
		"IS NOT NULL":     "[1 2 3 4 5]",
		"IS :: NODE":      "[1 2 3 4 5]",
		"IS NOT :: NODE":  "[]",
		"IS TYPED|A":      "[1 2 5]",
		"IS NULL, IS A&B": "[2]",
	} {
		query := "CYPHER 25 MATCH (n) WITH n ORDER BY n.id WITH n.id AS id, CASE n WHEN " + test + " THEN true ELSE false END AS found WITH * WHERE found RETURN collect(id)"
		if got := fmt.Sprint(run(t, g, query).Rows[0][0]); got != want {
			t.Errorf("WHEN %s: %s, want %s", test, got, want)
		}
	}
	for query, want := range map[string]string{
		"CYPHER 25 WITH 1 AS is RETURN CASE 1 WHEN is THEN 1 ELSE 2 END":                          "1",
		"CYPHER 25 WITH 1 AS is RETURN CASE 1 WHEN is + 0 THEN 1 ELSE 2 END":                      "1",
		"CYPHER 25 WITH 1 AS is RETURN CASE 1 WHEN is % 2 THEN 1 ELSE 2 END":                      "1",
		"CYPHER 25 WITH [1] AS is RETURN CASE 1 WHEN is[0] THEN 1 ELSE 2 END":                     "1",
		"CYPHER 5 WITH 1 AS is RETURN CASE 1 WHEN is - 0 THEN 1 ELSE 2 END":                       "1",
		"CYPHER 25 RETURN CASE null WHEN :R THEN 1 WHEN IS NOT R THEN 3 ELSE 2 END":               "2",
		"CYPHER 25 MATCH (n {id: 5}) RETURN [n IS TYPED, n IS NOT, n IS NOT TYPED, n IS NOT NOT]": "[true true false false]",
		"CYPHER 25 MATCH (n {id: 5}) RETURN [n IS LABELED, n IS NOT NFC, n IS NULL|TYPED]":        "[false true true]",
		"CYPHER 25 RETURN [x IN [1, null] WHERE x IS NULL | 2]":                                   "[2]",
		"CYPHER 25 RETURN [x IN [1, null] WHERE x IS NOT NULL | x]":                               "[1]",
		"CYPHER 25 RETURN [x IN ['a', 1] WHERE x IS NORMALIZED | x]":                              "[a]",
		"CYPHER 25 MATCH (n {id: 5}) RETURN [x IN [n] WHERE x IS NULL|TYPED | x.id]":              "[5]",
		"CYPHER 25 MATCH (n {id: 5}) RETURN [x IN [n, null] WHERE x IS TYPED | x.id]":             "[5]",
		"CYPHER 25 MATCH (n {id: 5}) RETURN [(n)-->(m) WHERE m.id IS NOT NULL | 1]":               "[]",
	} {
		if got := fmt.Sprint(run(t, g, query).Rows[0][0]); got != want {
			t.Errorf("%s: %s, want %s", query, got, want)
		}
	}
	for _, query := range []string{
		"CYPHER 25 RETURN CASE 1 WHEN :R THEN 1 END",
		"CYPHER 5 MATCH (n) RETURN CASE n WHEN IS A THEN 1 END",
		"CYPHER 5 MATCH (n) RETURN CASE n WHEN :A THEN 1 END",
	} {
		runErr(t, g, query)
	}
}
