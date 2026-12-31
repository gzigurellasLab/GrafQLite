package cypher

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// Every pair of the nodes would need 25,000,000 rows.
func TestPatternsAreJoinedByEquality(t *testing.T) {
	g := graph.New()
	run(t, g, "UNWIND range(1, 5000) AS i CREATE (:A {k: i, s: toString(i)}), (:B {k: i * 2.0, s: toString(i)})")
	for query, want := range map[string]int64{
		"MATCH (a:A), (b:B) WHERE a.k = b.k RETURN count(*)":                                   2500,
		"MATCH (a:A), (b:B) WHERE b.k = a.k AND a.s <> b.s RETURN count(*)":                    2500,
		"MATCH (a:A), (b:B) WHERE a.s = b.s AND a.k < 11 RETURN count(*)":                      10,
		"MATCH (a:A), (b:B) WHERE a.k = 5 AND b.k = 6 RETURN count(*)":                         1,
		"MATCH (a:A), (b:B), (c:!B) WHERE a.k = b.k AND c.k = b.k RETURN count(*)":             2500,
		"MATCH (a:A), (b:B {k: 4}), (c:A) WHERE a.k = b.k AND c.k = b.k RETURN count(*)":       1,
		"UNWIND [1, 2, 3] AS x MATCH (a:A), (b:B) WHERE a.k = x AND b.k = a.k RETURN count(*)": 1,
	} {
		if got := run(t, g, query).Rows[0][0]; got != want {
			t.Errorf("%s: got %v, want %d", query, got, want)
		}
	}
}

func TestEarlyConditionsKeepTheRowsOfTheWhere(t *testing.T) {
	g := graph.New()
	run(t, g, `CREATE (:A {x: 1}), (:A {x: 1.0}), (:A {x: 'a'}), (:A {x: [1]}), (:A), (:A {x: 0.0/0.0}), (:A {x: date('2020-01-01')}), (:A {x: true}),
		(:B {x: 1}), (:B {x: 1.0}), (:B {x: 'a'}), (:B {x: [1]}), (:B), (:B {x: 0.0/0.0}), (:B {x: date('2020-01-01')}), (:B {x: true}), (:A)-[:R {x: 1}]->(:B)`)
	for _, condition := range []string{
		"a.x = b.x", "a.x = 1", "b.x = 1 OR a.x IS NULL", "a.x = b.x OR a.x = 'a'", "a.x <> b.x", "a.x < b.x", "NOT a.x = b.x",
		"a.x = b.x AND a.x = 1", "a.x = b.x AND size(toStringOrNull(b.x)) = 1", "a.x IS NULL AND b.x IS NOT NULL", "a:A AND b.x IN [1, 'a']",
		"a.x IN [b.x, 1] AND a.x < 5 AND b.x < 5", "false", "null", "a.x = null", "a = b",
	} {
		// The list predicate is no early condition, so all pairs reach it.
		want := run(t, g, fmt.Sprintf("MATCH (a:A), (b:B) WHERE all(one IN [1] WHERE %s) RETURN a.x, b.x", condition)).Rows
		for _, patterns := range []string{"(a:A), (b:B)", "(a:A), (b:B), (:A {x: 'a'})", "(a:A), (b:B), ()-[r:R]->()"} {
			got := run(t, g, fmt.Sprintf("MATCH %s WHERE %s RETURN a.x, b.x", patterns, condition)).Rows
			if len(got) != len(want) {
				t.Errorf("MATCH %s WHERE %s: got %d rows, want %d", patterns, condition, len(got), len(want))
			}
		}
	}
}

// The paths would be 8,000,000 without the conditions.
func TestConditionsDropUnfinishedPaths(t *testing.T) {
	g := graph.New()
	run(t, g, "UNWIND range(0, 999) AS i CREATE (:N {k: i})")
	run(t, g, "MATCH (a:N), (b:N) WHERE b.k - a.k IN range(1, 20) CREATE (a)-[:R]->(b)")
	for query, want := range map[string]int64{
		"MATCH (a:N)-[:R]->(b)-[:R]->(c)-[:R]->(d) WHERE a.k < 2 RETURN count(*)":                 16000,
		"MATCH (a:N)-[:R]->(b)-[:R]->(c)-[:R]->(d) WHERE b.k = 1 RETURN count(*)":                 400,
		"MATCH (a:N) MATCH (a)-[:R]->(b)-[:R]->(c)-[:R]->(d) WHERE a.k < 2 RETURN count(*)":       16000,
		"MATCH (a:N)-[:R]->(b), (b)-[:R]->(c)-[:R]->(d) WHERE b.k = 1 RETURN count(*)":            400,
		"MATCH (b:N) WHERE b.k = 1 AND EXISTS { (x)-[:R]->(b) } AND (b)-[:R]->() RETURN count(*)": 1,
		"MATCH (a:N WHERE EXISTS { (a)-[:R]->(b) }), (b:N) WHERE b.k = 1 RETURN count(*)":         999,
		"MATCH p = ANY SHORTEST (a:N)-[:R]->+(b:N) WHERE a.k = 1 AND b.k = 50 RETURN length(p)":   3,
	} {
		if got := run(t, g, "CYPHER 25 "+query).Rows[0][0]; got != want {
			t.Errorf("%s: got %v, want %d", query, got, want)
		}
	}
}
