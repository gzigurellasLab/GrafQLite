package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// TestCoverageExprChildrenDirect drives the generic expression child-walker on each node
// type individually so every case branch is taken.
func TestCoverageExprChildrenDirect(t *testing.T) {
	v := VarExpr{Name: "x"}
	lit := LitExpr{Val: int64(1)}
	f := func(Expr) {}
	exprChildren(BinExpr{Op: "+", L: v, R: lit}, f)
	exprChildren(UnExpr{Op: "-", X: v}, f)
	exprChildren(ListExpr{Elems: []Expr{v, lit}}, f)
	exprChildren(MapExpr{Keys: []string{"k"}, Vals: []Expr{lit}}, f)
	exprChildren(PropExpr{Target: v, Key: "p"}, f)
	exprChildren(IndexExpr{Target: v, Index: lit}, f)
	exprChildren(SliceExpr{Target: v, From: lit, To: lit}, f)
}

// TestCoverageOrderByAggregate triggers the projection-row aggregate context by ordering on
// a nested aggregate expression.
func TestCoverageOrderByAggregate(t *testing.T) {
	g := graph.New()
	if _, err := g.AddNode(nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`MATCH (n) RETURN count(*) AS c ORDER BY count(*) + 1`,
		`RETURN min(1), max(2) AS t ORDER BY t + sum(3)`,
	} {
		qp, err := Parse(q)
		if err != nil {
			t.Fatalf("parse %q: %v", q, err)
		}
		_, _ = Exec(g, qp)
	}
}
