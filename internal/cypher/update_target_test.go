package cypher

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestSetAndRemoveTargets(t *testing.T) {
	for update, want := range map[string]string{
		"SET n['a'] = 1":                               "map[a:1 k:1]",
		"SET (n)['a'] = 1":                             "map[a:1 k:1]",
		"SET ((n)).a = 1":                              "map[a:1 k:1]",
		"SET CASE WHEN true THEN n END.a = 1":          "map[a:1 k:1]",
		"SET (CASE WHEN true THEN n END)['a'] = 1":     "map[a:1 k:1]",
		"SET {b: {c: n}}.b.c.a = 1":                    "map[a:1 k:1]",
		"SET startNode(r).a = 1, endNode(r)['b'] = 2":  "map[a:1 k:1]",
		"SET null.a = 1":                               "map[k:1]",
		"SET n.b.c.d = 1":                              "map[k:1]",
		"REMOVE n['k']":                                "map[]",
		"REMOVE n['k' + '']":                           "map[]",
		"REMOVE n['b']":                                "map[k:1]",
		"WITH n, '' AS e REMOVE n[e]":                  "map[k:1]",
		"REMOVE (n).k":                                 "map[]",
		"REMOVE (n)['k'], n.b":                         "map[]",
		"REMOVE {b: {c: n}}.b.c.k":                     "map[]",
		"REMOVE startNode(r).k":                        "map[]",
		"REMOVE CASE WHEN true THEN n END.k":           "map[]",
		"REMOVE null['k']":                             "map[k:1]",
		"FOREACH (key IN keys(n) | REMOVE n[key])":     "map[]",
		"MERGE (m:M) ON CREATE SET startNode(r).a = 1": "map[a:1 k:1]",

		"SET (n) = {a: 1}":     "error",
		"SET (n) += {a: 1}":    "error",
		"SET (n):B":            "error",
		"REMOVE (n):A":         "error",
		"SET (n.k) = 1":        "error",
		"SET n['a']['b'] = 1":  "error",
		"SET n['a'].b = 1":     "error",
		"SET n.a['b'] = 1":     "error",
		"SET [n][0].a = 1":     "error",
		"REMOVE n.a['b']":      "error",
		"REMOVE n['a']['b']":   "error",
		"REMOVE n":             "error",
		"REMOVE missing['k']":  "error",
		"REMOVE n[missing]":    "error",
		"REMOVE n[null]":       "error",
		"REMOVE n[1]":          "error",
		"REMOVE n[n.k]":        "error",
		"SET n[missing] = 1":   "error",
		"SET missing['a'] = 1": "error",
	} {
		g := graph.New()
		if _, err := Exec(g, mustParse(t, "CREATE (:A {k: 1})-[:R]->(:B)")); err != nil {
			t.Fatal(err)
		}
		got := "error"
		query, err := Parse("MATCH (n:A)-[r]->() " + update)
		if err == nil {
			_, err = Exec(g, query)
		}
		if err == nil {
			result, readErr := Exec(g, mustParse(t, "MATCH (n:A) RETURN properties(n)"))
			if readErr != nil {
				t.Fatal(readErr)
			}
			got = fmt.Sprint(result.RawRows[0][0])
		}
		if got != want {
			t.Errorf("%s: got %s (%v), want %s", update, got, err, want)
		}
		if err != nil && strings.Contains(err.Error(), "internal") {
			t.Errorf("%s: %v", update, err)
		}
	}
}
