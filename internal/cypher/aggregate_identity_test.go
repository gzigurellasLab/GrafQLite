package cypher

import (
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// Aggregates with different arguments are different, even when their arguments
// look alike once rendered. The expected values come from Neo4j 5.26.
func TestAggregatesWithDifferentArgumentsStayApart(t *testing.T) {
	const twoChildren = "CREATE (x:A {n: 1})-[:R]->(:A {n: 2}), (x)-[:R]->(:A {n: 3}) WITH count(*) AS z MATCH (a:A) "
	for query, want := range map[string][][]any{
		twoChildren + "RETURN sum(COUNT { (a)-->() }) + 10 * sum(COUNT { (a)-[:X]->() })":              {{int64(2)}},
		twoChildren + "RETURN sum(size([(a)-->(b) | 1])) + 10 * sum(size([(a)-[:X]->(b) | 1]))":        {{int64(2)}},
		twoChildren + "RETURN COUNT { (a)-->() }, COUNT { (a)<--() } ORDER BY COUNT { (a)<--() } DESC": {{int64(0), int64(1)}, {int64(0), int64(1)}, {int64(2), int64(0)}},
		"RETURN collect('1') + collect(1) + collect(1.0)":                                              {{[]any{"1", int64(1), 1.0}}},
		"RETURN collect(null) + collect('<nil>')":                                                      {{[]any{"<nil>"}}},
		"UNWIND [2, 1] AS x RETURN x AS `-x`, 1 ORDER BY -x":                                           {{int64(2), int64(1)}, {int64(1), int64(1)}},
	} {
		result, err := Exec(graph.New(), mustParse(t, query))
		if err != nil {
			t.Errorf("%s: %v", query, err)
		} else if !reflect.DeepEqual(result.Rows, want) {
			t.Errorf("%s\n got %v\nwant %v", query, result.Rows, want)
		}
	}
}

// Without input there are no groups. Only an aggregation without a grouping
// key returns a row, and a constant is a grouping key too.
func TestGroupingWithoutInputReturnsNoRow(t *testing.T) {
	for query, want := range map[string]int{
		"MATCH (a:Nope) RETURN count(*)":                               1,
		"MATCH (a:Nope) RETURN count(*) + 1, sum(a.x)":                 1,
		"MATCH (a:Nope) RETURN a.x, count(*)":                          0,
		"MATCH (a:Nope) RETURN count(*), 1":                            0,
		"MATCH (a:Nope) RETURN DISTINCT null AS n, count(*)":           0,
		"MATCH (a:Nope) RETURN $p AS p, count(*)":                      0,
		"MATCH (a:Nope) RETURN COUNT { (a)-->() } AS c, count(*)":      0,
		"MATCH (a:Nope) RETURN [(a)-->(b) | b] AS c, count(*)":         0,
		"MATCH (a:Nope) WITH 1 AS c, count(*) AS n RETURN n":           0,
		"CYPHER 25 MATCH (a:Nope) RETURN 1 AS c, count(*) GROUP BY ()": 1,
	} {
		result, err := ExecParams(graph.New(), mustParse(t, query), Params{"p": int64(1)})
		if err != nil {
			t.Errorf("%s: %v", query, err)
		} else if len(result.Rows) != want {
			t.Errorf("%s: got %v, want %d rows", query, result.Rows, want)
		}
	}
}
