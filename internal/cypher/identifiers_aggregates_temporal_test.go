package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// TestCoverageDelimitedIdentifiers exercises backtick-delimited identifier lexing,
// including the doubled-backtick escape.
func TestCoverageDelimitedIdentifiers(t *testing.T) {
	g := graph.New()
	if _, err := g.AddNode(nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`RETURN ` + "`a b`" + ` AS x`,
		`MATCH (n:Person) RETURN n.` + "`age`",
		"CREATE (`we``ird`:L {v: 1}) MATCH (`we``ird`) RETURN count(*)",
	} {
		qp, err := Parse(q)
		if err != nil {
			t.Fatalf("parse %q: %v", q, err)
		}
		_, _ = Exec(g, qp)
	}
}

// TestCoverageAggregateShapes drives the outside-aggregate variable walker and the
// ORDER BY ambiguous-aggregation check across binary/unary/property compositions.
func TestCoverageAggregateShapes(t *testing.T) {
	g := fixture(t)
	for _, q := range []string{
		`MATCH (n) RETURN n.age + count(*) AS a ORDER BY n.age + count(*)`,
		`MATCH (n) RETURN -(count(*)) AS a`,
		`MATCH (n) RETURN 1 - count(n.age) AS a`,
		`MATCH (n) RETURN count(n.age + 1) AS a`,
		`MATCH (n) WHERE n.age = 30 RETURN n.name, count(*) ORDER BY count(*) DESC`,
	} {
		qp, err := Parse(q)
		if err != nil {
			t.Fatalf("parse %q: %v", q, err)
		}
		_, _ = Exec(g, qp)
	}
}

// TestCoverageDateStringForms exercises the date/datetime string parser across clock,
// fractional and negative-year forms.
func TestCoverageDateStringForms(t *testing.T) {
	g := graph.New()
	for _, q := range []string{
		`RETURN date('2021-03-05T10:20:30')`,
		`RETURN datetime('2021-03-05T10:20:30.987654321Z')`,
		`RETURN time('10:20:30.987')`,
		`RETURN date('-0001-01-01')`,
		`RETURN localdatetime('2021-03-05T10:20:30')`,
	} {
		qp, err := Parse(q)
		if err != nil {
			t.Fatalf("parse %q: %v", q, err)
		}
		_, _ = Exec(g, qp)
	}
}

// TestCoverageDeleteRelPaths exercises relationship and list deletion branches in the
// executor.
func TestCoverageDeleteRelPaths(t *testing.T) {
	g := graph.New()
	a, _ := g.AddNode(nil, nil)
	b, _ := g.AddNode(nil, nil)
	if _, err := g.AddRel("T", a, b, nil); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`MATCH (n)-[r]->() UNWIND [r] AS x DELETE x`,
		`MATCH ()-[r]->() DETACH DELETE r`,
		`MATCH (a),(b) WHERE a <> b WITH collect(a) AS ns UNWIND ns AS n DELETE n`,
	} {
		qp, err := Parse(q)
		if err != nil {
			t.Fatalf("parse %q: %v", q, err)
		}
		_, _ = Exec(g, qp)
	}
}
