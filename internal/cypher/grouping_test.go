package cypher

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// The errors were observed on Neo4j 2026.11.
func TestExpressionsThatAreNotGrouped(t *testing.T) {
	for _, tc := range []struct{ query, names, place string }{
		{"MATCH (n) RETURN n.a + count(*)", "n", "(offset: 17)"},
		{"MATCH (n) WITH n.a + count(*) AS x RETURN x", "n", "(offset: 15)"},
		{"MATCH (n) RETURN n.a, n.a + n.b + count(*)", "n", "(offset: 28)"},
		{"MATCH (n) RETURN n.a + n.b, n.a + count(*)", "n", "(offset: 28)"},
		{"MATCH (n), (m) RETURN n.a + m.b + count(*)", "n, m", "(offset: 22)"},
		{"MATCH (n) RETURN {a: n.a, c: count(*)}", "n", "(offset: 21)"},
		{"MATCH (n) RETURN CASE WHEN n.a = 1 THEN count(*) END", "n", "(offset: 27)"},
		{"MATCH (n) RETURN n{.a, c: count(*)}", "n", "(offset: 17)"},
		{"MATCH (n) RETURN size([n.a, count(*)])", "n", "(offset: 23)"},
		{"MATCH (n) RETURN [x IN [1] | x + n.a] + count(*)", "n", "(offset: 33)"},
		{"MATCH (n) RETURN any(x IN n.a WHERE x > 0) AND count(*) > 0", "n", "(offset: 26)"},
		{"MATCH (n) RETURN n:A AND count(*) > 1", "n", "(offset: 17)"},
		{"MATCH (n) RETURN toUpper(n.a), toUpper(n.a) + count(*)", "n", "(offset: 39)"},
		{"MATCH (n) RETURN EXISTS { (n)-->() } AND count(*) > 0", "n", ""},
		{"CYPHER 25 MATCH (n) RETURN n.a + count(*)", "n", "(offset: 27)"},
		{"CYPHER 25 MATCH (n) RETURN n.a, n.b, count(*) GROUP BY n.a", "n", "(offset: 32)"},
		{"CYPHER 25 MATCH (n) RETURN n.a AS a, n.b + count(*) GROUP BY a", "n", "(offset: 37)"},
		{"CYPHER 25 MATCH (n) RETURN n.a GROUP BY ()", "n", "(offset: 27)"},
	} {
		query, err := Parse(tc.query)
		if err == nil {
			err = AnalyzeQuery(query)
		}
		if err == nil || !strings.HasPrefix(err.Error(), "cypher: Aggregation column contains implicit grouping expressions.") || !strings.HasSuffix(err.Error(), "Illegal expression(s): "+tc.names) {
			t.Errorf("%s: %v, want the illegal expressions %s", tc.query, err, tc.names)
			continue
		}
		if place, _ := ErrorPlace(err, tc.query); !strings.Contains(place, tc.place) {
			t.Errorf("%s: place %q, want %s", tc.query, place, tc.place)
		}
		want := "a non-grouping sub-expression `" + strings.ReplaceAll(tc.names, ", ", "` and `") + "`."
		if status := gqlstatus.Of(err); status == nil || status.Cause == nil || !strings.Contains(status.Cause.Description(), want) {
			t.Errorf("%s: status %+v, want %s", tc.query, status, want)
		}
	}
}

func TestExpressionsThatAreGrouped(t *testing.T) {
	g := fixture(t)
	for query, want := range map[string]string{
		"UNWIND [{a: 1, b: 2}] AS n RETURN n, n.a + count(*) AS r":                                         "2",
		"UNWIND [{a: 1, b: 2}] AS n RETURN n.a, CASE n.a WHEN 1 THEN count(*) END AS r":                    "1",
		"UNWIND [{a: 1, b: 2}] AS n RETURN n.a AS x, [x IN [1] | x + n.a] + count(*) AS r":                 "[2 1]",
		"UNWIND [{a: 1, b: 2}] AS n RETURN n.b, {x: count(*), y: n.b} AS r":                                "map[x:1 y:2]",
		"MATCH (n:Person {name: 'Alice'}) RETURN n, COUNT { (n)-->() } * 0 + count(*) AS r":                "1",
		"CYPHER 25 UNWIND [{a: 1, b: 2}] AS n RETURN n.a AS a, n.b + count(*) AS r GROUP BY n":             "3",
		"CYPHER 25 UNWIND [{a: 1, b: 2}] AS n RETURN n.a + n.b AS s, n.a + n.b + count(*) AS r GROUP BY s": "4",
	} {
		got := run(t, g, query)
		if len(got.Rows) != 1 || fmt.Sprint(got.Rows[0][1]) != want {
			t.Errorf("%s: %v, want %v", query, got.Rows, want)
		}
	}
}

func TestVariablesOfExpressions(t *testing.T) {
	for expression, want := range map[string]string{
		"a.x + b.y[c] + d":                                    "a b c d",
		"CASE a WHEN b THEN c ELSE d END":                     "a b c d",
		"[x IN a WHERE x > b | x + c]":                        "a b c",
		"any(x IN a WHERE x = b)":                             "a b",
		"reduce(s = a, x IN b | s + x + c)":                   "a b c",
		"a:Person AND b IS :: INTEGER":                        "a b",
		"a[b..c]":                                             "a b c",
		"EXISTS { MATCH (a)-[b]->() WHERE c.x = 1 RETURN 1 }": "a b c",
		"[(a)-->(b) WHERE c.x = 1 | d.x]":                     "a b c d",
		"exists((a)-->())":                                    "a",
		"a{.x, y: b.y}":                                       "a b",
	} {
		query := mustParse(t, "RETURN "+expression)
		got := exprVars(query.Clauses[0].(ReturnClause).Items[0].Expr)
		slices.Sort(got)
		if strings.Join(got, " ") != want {
			t.Errorf("%s: %v, want %s", expression, got, want)
		}
	}
}
