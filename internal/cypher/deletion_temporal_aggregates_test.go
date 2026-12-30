package cypher

import (
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// TestCoverageDeleteOps exercises the DELETE clause and deleteValue across node,
// relationship, list and detach forms.
func TestCoverageDeleteOps(t *testing.T) {
	g2 := graph.New()
	n1, _ := g2.AddNode(nil, nil)
	n2, _ := g2.AddNode(nil, nil)
	if _, err := g2.AddRel("T", n1, n2, nil); err != nil {
		t.Fatal(err)
	}
	run(t, g2, `MATCH ()-[r]->() DELETE r`)
	if len(g2.Rels()) != 0 {
		t.Fatalf("expected relationships deleted, got %d", len(g2.Rels()))
	}

	g3 := graph.New()
	m1, _ := g3.AddNode(nil, nil)
	m2, _ := g3.AddNode(nil, nil)
	if _, err := g3.AddRel("T", m1, m2, nil); err != nil {
		t.Fatal(err)
	}
	run(t, g3, `MATCH (n)-[r]->() DETACH DELETE n`)

	g4 := graph.New()
	if _, err := g4.AddNode(nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := g4.AddNode(nil, nil); err != nil {
		t.Fatal(err)
	}
	run(t, g4, `MATCH (n) UNWIND [n] AS x DELETE x`)
	if len(g4.Nodes()) != 0 {
		t.Fatalf("expected all nodes deleted via list, got %d", len(g4.Nodes()))
	}
}

// TestCoverageTemporalEpoch exercises the epoch-based constructors and a broad set
// of temporal accessors across every temporal type. Correctness is covered by the
// TCK; here each accessor branch must execute cleanly.
func TestCoverageTemporalEpoch(t *testing.T) {
	g := graph.New()
	// datetime.fromepoch / fromepochmillis via direct calls.
	d, err := fnDateTimeFromEpoch([]any{int64(0), int64(500_000_000)})
	if err != nil {
		t.Fatal(err)
	}
	if s, ok := d.(DateTimeValue); !ok || s.t.UnixNano() != 500_000_000 {
		t.Fatalf("fromepoch: %v", d)
	}
	dm, err := fnDateTimeFromEpochMillis([]any{int64(-1)})
	if err != nil {
		t.Fatal(err)
	}
	if s, ok := dm.(DateTimeValue); !ok || s.t.UnixMilli() != -1 {
		t.Fatalf("fromepochmillis: %v", dm)
	}
	// Error paths.
	if _, err := fnDateTimeFromEpoch([]any{int64(0)}); err == nil {
		t.Fatal("expected arity error")
	}
	if _, err := fnDateTimeFromEpochMillis([]any{}); err == nil {
		t.Fatal("expected arity error")
	}

	for _, q := range []string{
		`RETURN datetime({year: 2021, month: 6, day: 5}).epochSeconds`,
		`RETURN date('2021-10-01').quarterOfYear`,
		`RETURN datetime({year: 2020, month: 3}).monthOfYear`,
		`RETURN localtime({hour: 5, minute: 7}).minuteOfHour`,
		`RETURN date('2021-01-05').dayOfWeek`,
		`RETURN datetime({year: 2020, month: 2, day: 3}).monthOfQuarter`,
		`RETURN time({hour: 1, minute: 2, second: 30}).millisecondOfSecond`,
		`RETURN localtime({hour: 1}).microsecondOfSecond`,
	} {
		if res := run(t, g, q); res.RowCount() != 1 {
			t.Fatalf("%q: expected 1 row", q)
		}
	}
}

// TestCoverageNodeCompare exercises total-ordering comparisons involving node and
// relationship values by ID.
func TestCoverageNodeCompare(t *testing.T) {
	g := graph.New()
	n1, _ := g.AddNode([]string{"A"}, nil)
	if _, err := g.AddRel("T", n1, n1, nil); err != nil {
		t.Fatal(err)
	}
	res := run(t, g, `MATCH (n) RETURN n = n AS eq`)
	if got := col(res, 0)[0]; !reflect.DeepEqual(got, true) {
		t.Fatalf("node self-compare: %v", got)
	}
}

// TestCoverageNestedAggregate exercises nested aggregate substitution in projections.
func TestCoverageNestedAggregate(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `MATCH (n) RETURN count(n.age) + count(*) AS total`)
	if res.RowCount() != 1 {
		t.Fatalf("expected single row")
	}
}
