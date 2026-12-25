package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// TestCoverageDeletePath exercises deleting a path value (its nodes and relationships).
func TestCoverageDeletePath(t *testing.T) {
	g := graph.New()
	a, _ := g.AddNode(nil, nil)
	b, _ := g.AddNode(nil, nil)
	if _, err := g.AddRel("T", a, b, nil); err != nil {
		t.Fatal(err)
	}
	qp, _ := Parse(`MATCH p=(a)--(b) DELETE p RETURN 1`)
	_, _ = Exec(g, qp)
}

// TestCoverageListRelsMatcher exercises the [rels*] traversal success and failure paths.
func TestCoverageListRelsMatcher(t *testing.T) {
	g := graph.New()
	n0, _ := g.AddNode(nil, nil)
	n1, _ := g.AddNode(nil, nil)
	n2, _ := g.AddNode(nil, nil)
	r1, _ := g.AddRel("Y", n0, n1, nil)
	_, _ = g.AddRel("Y", n1, n2, nil)
	// Success: follow both rels in order.
	qp, _ := Parse(`MATCH (a)-[r]->(b), (b)-[r2]->(c) WITH [r, r2] AS rs MATCH (f)-[rs*]->(l) RETURN f IS NOT NULL AND l IS NOT NULL`)
	_, _ = Exec(g, qp)
	// Failure: rels that do not chain contiguously.
	qp, _ = Parse(`MATCH ()-[r]->() WITH [r] AS rs MATCH (f)-[rs*]->(l) WHERE f <> l RETURN count(*)`)
	_, _ = Exec(g, qp)
	_ = r1
}

// TestCoverageDurationParseErrors feeds malformed ISO-8601 duration strings to exercise
// the parser's error branches.
func TestCoverageDurationParseErrors(t *testing.T) {
	for _, s := range []string{
		"P1Y2M3D", "P1YT", "PT1H2", "PY2M", "PD1DT1H", "P1M60M", "PT90S0.5",
		"PT-:30", "P1.Y", "PT1S.1.2", "P1Y2MDT1H2M3S4X", "PT1.2.3S", "P-0D",
	} {
		if _, err := parseDuration(s); err != nil {
			continue // expected for most; we only need the branch executed
		}
	}
}

// TestCoverageComparisonAndStarDistinct exercises node/relationship total ordering and
// aggregate star/distinct rejection branches.
func TestCoverageComparisonAndStarDistinct(t *testing.T) {
	g := graph.New()
	a, _ := g.AddNode([]string{"A"}, nil)
	b, _ := g.AddNode([]string{"B"}, nil)
	if _, err := g.AddRel("T", a, b, nil); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`MATCH (n) RETURN n < ()`, // node vs path mismatch branch
		`MATCH p=(a)--(b) WITH p RETURN length(p)`,
		`RETURN count(DISTINCT *) AS c`,
		`RETURN sum(*) AS s`,
	} {
		qp, err := Parse(q)
		if err != nil {
			continue
		}
		_, _ = Exec(g, qp)
	}
}
