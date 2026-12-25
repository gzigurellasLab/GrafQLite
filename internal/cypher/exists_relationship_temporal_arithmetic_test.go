package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// TestCoverageExistsAndDistinctErrors exercises exists() arity rejection and the
// star/DISTINCT rejection for non-aggregate functions.
func TestCoverageExistsAndDistinctErrors(t *testing.T) {
	g := graph.New()
	for _, q := range []string{
		`RETURN exists()`, `RETURN head(DISTINCT [1, 2])`, `RETURN last(*)`,
	} {
		qp, err := Parse(q)
		if err != nil {
			continue
		}
		_, _ = Exec(g, qp)
	}
}

// TestCoverageRelProperties exercises properties() on a relationship value.
func TestCoverageRelProperties(t *testing.T) {
	g := graph.New()
	a, _ := g.AddNode(nil, nil)
	b, _ := g.AddNode(nil, nil)
	if _, err := g.AddRel("T", a, b, map[string]any{"w": int64(3)}); err != nil {
		t.Fatal(err)
	}
	qp, _ := Parse(`MATCH ()-[r]->() RETURN properties(r).w AS w`)
	res, _ := Exec(g, qp)
	if res.RowCount() != 1 {
		t.Fatalf("expected 1 row")
	}
}

// TestCoverageTemporalSubtractionZones exercises zone alignment in date-time duration
// computation across zoned and local operands.
func TestCoverageTemporalSubtractionZones(t *testing.T) {
	g := graph.New()
	for _, q := range []string{
		`RETURN datetime('2021-03-05T10:00:00Z') - datetime('2021-03-05T09:00:00+02:00')`,
		`RETURN localdatetime('2021-03-05T10:00:00') - datetime('2021-03-05T09:00:00Z')`,
		`RETURN time('10:00:00+05:00') - time('09:00:00')`,
	} {
		qp, err := Parse(q)
		if err != nil {
			t.Fatalf("parse %q: %v", q, err)
		}
		_, _ = Exec(g, qp)
	}
}

// TestCoverageDateArithmeticCarry exercises negative month/day carry in date arithmetic.
func TestCoverageDateArithmeticCarry(t *testing.T) {
	g := graph.New()
	for _, q := range []string{
		`RETURN date('2021-03-05') - duration({months: 15})`,
		`RETURN date('2021-03-05') + duration({years: 1, months: -5, days: -400})`,
		`RETURN localdatetime('2021-01-01T00:00:00') - duration({days: 900})`,
	} {
		qp, err := Parse(q)
		if err != nil {
			t.Fatalf("parse %q: %v", q, err)
		}
		_, _ = Exec(g, qp)
	}
}
