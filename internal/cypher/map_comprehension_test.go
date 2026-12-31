package cypher

import (
	"reflect"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestMapComprehensionReadsConditionsAndLabels(t *testing.T) {
	g := graph.New()
	run(t, g, `CREATE (:A {s: 'x', id: 1})`)
	for query, want := range map[string]any{
		`WITH {a: 1, b: null} AS map RETURN {k: v IN map WHERE v IS NOT NULL | k : v}`:         map[string]any{"a": int64(1)},
		`RETURN {k: v IN null WHERE v IS NOT NULL | k : v}`:                                    nil,
		`RETURN {k: v IN {a: 1} WHERE v IS :: INTEGER | k : v}`:                                map[string]any{"a": int64(1)},
		`RETURN {k: v IN {a: 1} WHERE 1 < 2 | k : {x IN [v] | 'b' : x}}`:                       map[string]any{"a": map[string]any{"b": int64(1)}},
		`MATCH (n) RETURN {x IN [n] WHERE x:A | 'k' : x.id}`:                                   map[string]any{"k": int64(1)},
		`MATCH (n) RETURN {x IN [n] WHERE x:B|A | x.s : 1}`:                                    map[string]any{"x": int64(1)},
		`MATCH (n) RETURN {x IN [n] WHERE x:A&B | toString(x.id) : 1}`:                         map[string]any{},
		`MATCH (n) RETURN {x IN [n] WHERE x:A | CASE x WHEN n THEN 'end' END : x:A}`:           map[string]any{"end": true},
		`MATCH (n) RETURN {x IN [n] | CASE WHEN x:A THEN 'a' ELSE 'b' END : x:B}`:              map[string]any{"a": false},
		`MATCH (n) RETURN {k: v IN {a: n} | [n:A, k][1] : v:A}`:                                map[string]any{"a": true},
		`MATCH (n) RETURN {x IN [n] | head([k IN ['a'] WHERE x:A | k]) : [y IN [x] | y:B][0]}`: map[string]any{"a": false},
		`WITH 1 AS v RETURN {k: v IN [1, 2]}`:                                                  map[string]any{"k": true},
		`WITH 1 AS v RETURN {k: v IN [1, 2], z: [x IN [1] WHERE x > 1 | x]}`:                   map[string]any{"k": true, "z": []any{}},
		`WITH 1 AS v RETURN {k: v IN [x IN [1] WHERE x > 1 | x]}`:                              map[string]any{"k": false},
	} {
		if got := run(t, g, "CYPHER 25 "+query).Rows[0][0]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %v, want %v", query, got, want)
		}
	}
}

func TestMapComprehensionChecksTypes(t *testing.T) {
	g := graph.New()
	run(t, g, `CREATE (:A)-[:K]->(:B)`)
	for query, want := range map[string]string{
		`RETURN {x IN [1] | x : 1}`:                         "Type mismatch: expected String but was Integer",
		`RETURN {x IN [1] WHERE x | 'a' : 1}`:               "Type mismatch: expected Boolean but was Integer",
		`MATCH (n) RETURN {k: v IN n | k : v}`:              "Type mismatch: expected Map but was Node",
		`MATCH ()-[r]->() RETURN {k: v IN r | k : v}`:       "Type mismatch: expected Map but was Relationship",
		`RETURN {x IN [1]}`:                                 "Invalid input '}': expected an expression, 'WHERE' or '|'",
		`UNWIND [1, 'a'] AS y RETURN {k: v IN y | 'a' : 1}`: "Type mismatch: expected a map but was Long(1)",
		`WITH [1, 'a'] AS l RETURN {x IN l | x : 1}`:        "Expected Long(1) to be a String, but it was a `Long`",
	} {
		if err := runErr(t, g, "CYPHER 25 "+query); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", query, err, want)
		}
	}
}
