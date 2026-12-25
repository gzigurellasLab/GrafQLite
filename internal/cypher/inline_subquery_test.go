package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestInlineCallSubqueryCorrelation(t *testing.T) {
	g := graph.New()
	res := run(t, g, `UNWIND [1,2,3] AS x CALL { WITH x RETURN x * 2 AS y } RETURN y ORDER BY y`)
	got := col(res, 0)
	want := []any{int64(2), int64(4), int64(6)}
	if len(got) != len(want) {
		t.Fatalf("subquery rows = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("subquery row %d = %v, want %v", i, got[i], want[i])
		}
	}
}

func TestInlineCallSubqueryRollback(t *testing.T) {
	g := graph.New()
	if err := runErr(t, g, `CALL { CREATE (:Probe) RETURN 1 / 0 AS impossible } RETURN impossible`); err == nil {
		t.Fatal("failed subquery unexpectedly committed")
	}
	if got := g.NodeCount(); got != 0 {
		t.Fatalf("failed subquery left %d nodes, want 0", got)
	}
}
