package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestConditionsOfUnnamedElements(t *testing.T) {
	g := graph.New()
	run(t, g, "CREATE (:A {v: 1})-[:R]->(:A {v: 2})")
	for query, want := range map[string]int64{
		"MATCH (WHERE true) RETURN count(*)":                                     2,
		"MATCH (WHERE false) RETURN count(*)":                                    0,
		"MATCH (WHERE (1 = 1)) RETURN count(*)":                                  2,
		"MATCH (WHERE [true][0]) RETURN count(*)":                                2,
		"MATCH (WHERE {a: true}.a) RETURN count(*)":                              2,
		"MATCH (WHERE EXISTS { (:A) }) RETURN count(*)":                          2,
		"MATCH (:A)-[WHERE true]->(WHERE true) RETURN count(*)":                  1,
		"MATCH (:A)-[WHERE false]->() RETURN count(*)":                           0,
		"MATCH ((:A)-[WHERE true]->(WHERE true)){1,2} RETURN count(*)":           1,
		"WITH true AS where MATCH (WHERE where) RETURN count(*)":                 2,
		"MATCH (where) RETURN count(where)":                                      2,
		"MATCH (where:A) RETURN count(where)":                                    2,
		"MATCH (where IS A) RETURN count(where)":                                 2,
		"MATCH (where {v: 1}) RETURN count(where)":                               1,
		"MATCH (where WHERE where.v = 1) RETURN count(where)":                    1,
		"MATCH (:A)-[where]->() RETURN count(where)":                             1,
		"MATCH (:A)-[WHERE *1..2]->(x) RETURN count(*)":                          1,
		"MATCH (:A)-[where {v: 1}]->(x) RETURN count(*)":                         0,
		"CREATE (where {v: 3}) WITH where MATCH (where) RETURN where.v - 2 AS r": 1,
	} {
		if got := run(t, g, query).Rows; len(got) != 1 || got[0][0] != want {
			t.Errorf("%s = %v, want %d", query, got, want)
		}
		run(t, g, "MATCH (n {v: 3}) DELETE n")
	}
	if got, err := ExecParams(g, mustParse(t, "MATCH (WHERE $yes) RETURN count(*) AS c"), Params{"yes": true}); err != nil || got.Rows[0][0] != int64(2) {
		t.Errorf("WHERE $yes = %v, %v", got, err)
	}
}
