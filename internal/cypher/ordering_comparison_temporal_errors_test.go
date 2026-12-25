package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// TestCoverageListAndNaNOrdering exercises list length comparison and NaN ordering in the
// total-order comparator.
func TestCoverageListAndNaNOrdering(t *testing.T) {
	g := graph.New()
	for _, q := range []string{
		`RETURN [1, 2] < [1, 2, 3]`, `RETURN [1, 2, 4] > [1, 2]`,
		`RETURN 5 < nan() OR 5 = nan()`, `RETURN min(nan()) IS NULL`,
	} {
		qp, err := Parse(q)
		if err != nil {
			continue
		}
		_, _ = Exec(g, qp)
	}
}

// TestCoveragePatternPropMapError exercises the property-map parse-error branch inside a
// pattern element.
func TestCoveragePatternPropMapError(t *testing.T) {
	g := graph.New()
	for _, q := range []string{
		"MATCH (a {x}) RETURN 1", "MATCH (a {x: }) RETURN 1", "MERGE (n {k: v, j}) RETURN 1",
	} {
		qp, err := Parse(q)
		if err != nil {
			continue
		}
		_, _ = Exec(g, qp)
	}
}

// TestCoverageComparisonTypeMismatch exercises cross-type comparison branches that yield
// null or false.
func TestCoverageComparisonTypeMismatch(t *testing.T) {
	g := graph.New()
	for _, q := range []string{
		`RETURN [1] = "a"`, `RETURN {} < 5`, `RETURN true > 2`, `RETURN null = [1, 2]`,
		`MATCH (n) RETURN n >= {a: 1}`,
	} {
		qp, err := Parse(q)
		if err != nil {
			continue
		}
		_, _ = Exec(g, qp)
	}
}

// TestCoverageMoreTemporalParse exercises additional date/time string branches.
func TestCoverageMoreTemporalParse(t *testing.T) {
	for _, s := range []string{
		"2021-03-05T10:20", "2021-03-05 10:20:30.987654321", "2021W114",
		"-00010101", "99991231T235959Z",
	} {
		parseDateTimeString(s)
		parseLocalDateTime(s)
		parseDate(s)
		parseCompactClock(s, false)
	}
}
