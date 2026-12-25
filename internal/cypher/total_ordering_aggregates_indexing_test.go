package cypher

import (
	"math"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// TestCoverageCompareTotalDirect drives the total-order comparator across every value
// group and cross-group boundary so each branch is taken.
func TestCoverageCompareTotalDirect(t *testing.T) {
	g := graph.New()
	n1, _ := g.AddNode([]string{"A"}, nil)
	n2, _ := g.AddNode([]string{"B"}, nil)
	r1, _ := g.AddRel("T", n1, n2, nil)
	pairs := [][2]any{
		{n1, n2}, {r1, r1},
		{[]any{int64(1)}, []any{int64(1), int64(2)}},
		{[]any{int64(1), 2}, []any{int64(1)}},
		{[]any{int64(1)}, []any{int64(1)}},
		{math.NaN(), int64(5)}, {int64(5), math.NaN()},
		{map[string]any{"a": 1}, map[string]any{"b": 2}},
	}
	for _, p := range pairs {
		_, _ = compareTotal(p[0], p[1])
	}
	_, _ = compareSameGroup(n1, n2)
	_, _ = compareSameGroup(r1, r1)
}

// TestCoverageEmptyAggregation exercises aggregate resolution over zero input rows so the
// empty-accumulator branch in projection is taken.
func TestCoverageEmptyAggregation(t *testing.T) {
	g := graph.New()
	for _, q := range []string{
		`MATCH (n:NoSuchLabel) WHERE false RETURN count(*), avg(n.age), min(n.x)`,
		`WITH 1 AS x LIMIT 0 RETURN collect(x)[0] IS NULL, sum(1) + 1`,
	} {
		qp, err := Parse(q)
		if err != nil {
			t.Fatalf("parse %q: %v", q, err)
		}
		_, _ = Exec(g, qp)
	}
}

// TestCoverageVarIndexSlice drives the semantic checker's index and slice branches using
// variable targets so scope checking walks them.
func TestCoverageVarIndexSlice(t *testing.T) {
	g := graph.New()
	for _, q := range []string{
		`WITH [1, 2] AS l RETURN l[0], l[..1], l[0..9]`,
		`MATCH (n) WITH n WHERE n['age'] IS NOT NULL RETURN n`,
	} {
		qp, err := Parse(q)
		if err != nil {
			t.Fatalf("parse %q: %v", q, err)
		}
		_, _ = Exec(g, qp)
	}
}
