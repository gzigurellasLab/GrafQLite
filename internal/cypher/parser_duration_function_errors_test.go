package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// TestCoverageMiscParserBranches feeds malformed clauses to exercise remaining parser error
// branches that parse past the first token before failing.
func TestCoverageMiscParserBranches(t *testing.T) {
	g := graph.New()
	for _, q := range []string{
		"MATCH (a {x}) RETURN 1", "MERGE (n {k: , j}) RETURN 1",
		"OPTIONAL MATCH (n) WHERE AND", "WITH n SET x.y = z RETURN 1",
		"CREATE ()-[:T {}]->() RETURN 1", "MATCH (a)-[r:T {}]->(b) RETURN 1",
	} {
		qp, err := Parse(q)
		if err != nil {
			continue
		}
		_, _ = Exec(g, qp)
	}
}

// TestCoverageMoreDurationForms exercises additional valid and edge-case ISO duration forms.
func TestCoverageMoreDurationForms(t *testing.T) {
	inputs := []string{
		"P1Y2M3DT4H5M6S7X", "PT01:02:03.000", "P-1Y-2M-3DT-4H-5M-6S", "PT-0.001S", "-P2DT0.000000001S",
		"P0Y0M0DT0H0M0S", "PT999999999999S", "P182Y", "PT1H2M3.45S",
	}
	for _, s := range inputs {
		parseDuration(s)
	}
}

// TestCoverageFunctionTypeErrors exercises more argument-type error branches across a wide
// set of functions in one pass.
func TestCoverageFunctionTypeErrors(t *testing.T) {
	g := graph.New()
	for _, q := range []string{
		`RETURN head({a: 1})`, `RETURN keys([1,2])`, `RETURN values(5)`, `RETURN single(7)`,
		`RETURN reverse("abc") + ""`, `RETURN join(5, ",")`, `RETURN split(5, ",")[0]`,
		`RETURN left(true, 2)`, `RETURN right(true, 2)`, `RETURN trim(5)`, `RETURN ltrim(7)`,
		`RETURN substring("abc", "x", 1)`, `RETURN replace(true, "a", "b")`,
		`RETURN toInteger([1])`, `RETURN toString(null) IS NULL`, `RETURN sign([1])`,
	} {
		qp, err := Parse(q)
		if err != nil {
			continue
		}
		_, _ = Exec(g, qp)
	}
}
