package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// TestCoverageDeleteValueDirect exercises every branch of deleteValue directly.
func TestCoverageDeleteValueDirect(t *testing.T) {
	g := graph.New()
	a, _ := g.AddNode(nil, nil)
	b, _ := g.AddNode(nil, nil)
	r, _ := g.AddRel("T", a, b, nil)
	_ = deleteValue(g, nil, false)
	_ = deleteValue(g, PathValue{a, r, b}, true)
	_ = deleteValue(g, []any{b}, false)
	if err := deleteValue(g, 5, false); err == nil {
		t.Fatal("expected error for non-entity delete target")
	}
}

// TestCoverageNodeRelOrdering exercises total-ordering comparison of node and
// relationship values (by ID).
func TestCoverageNodeRelOrdering(t *testing.T) {
	g := graph.New()
	a, _ := g.AddNode([]string{"A"}, nil)
	b, _ := g.AddNode([]string{"B"}, nil)
	if _, err := g.AddRel("T", a, b, nil); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`MATCH (n1),(n2) WHERE n1 <> n2 WITH collect(n1)[0] AS x, collect(n2)[0] AS y RETURN x < y OR x = y`,
		`MATCH ()-[r]->() WITH collect(r)[0] AS a, collect(r)[1] AS b WHERE a IS NOT NULL AND b IS NOT NULL RETURN a <= b`,
	} {
		qp, err := Parse(q)
		if err != nil {
			t.Fatalf("parse %q: %v", q, err)
		}
		_, _ = Exec(g, qp)
	}
}

// TestCoverageTemporalParseVariants exercises remaining date/time string parse branches.
func TestCoverageTemporalParseVariants(t *testing.T) {
	for _, s := range []string{
		"2021-3-5", "2021-03-05T9:05", "2021-03-05 10:20:30", "2021-03-05T10:20:30.987654321+02:00",
		"2021-03-05T10:20:30Z", "-2021-03-05", "0000-00-00", "9999-12-31T23:59:59.999999999Z",
	} {
		if _, err := parseDateTimeString(s); err != nil {
			continue
		}
	}
	for _, s := range []string{"P1Y2M", "PT1H", "P0D", "PT-5S"} {
		parseDuration(s)
	}
}

// TestCoverageStarDistinctRejection exercises aggregate star/distinct rejection branches.
func TestCoverageStarDistinctRejection(t *testing.T) {
	g := graph.New()
	for _, q := range []string{
		`RETURN count(*) + 0`, `RETURN sum(DISTINCT 1)`, `RETURN min(5) = max(5)`,
	} {
		qp, err := Parse(q)
		if err != nil {
			continue
		}
		_, _ = Exec(g, qp)
	}
}
