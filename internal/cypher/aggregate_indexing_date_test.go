package cypher

import (
	"testing"
)

// TestCoverageAggregateSubstitution drives the aggregate-resolution closure across items
// that mix aggregates with other expressions, including multiple aggregates per item.
func TestCoverageAggregateSubstitution(t *testing.T) {
	g := fixture(t)
	for _, q := range []string{
		`MATCH (n) RETURN count(*), count(n.age) + min(1)`,
		`MATCH (n) WITH n LIMIT 3 RETURN sum(n.age) - avg(n.age) AS d, max(n.age) * 2`,
		`RETURN count(5), collect(5)[0] IS NULL`,
		`MATCH (n) WHERE true RETURN min(n.age), max(n.age) + 1, count(*) % 2`,
	} {
		qp, err := Parse(q)
		if err != nil {
			t.Fatalf("parse %q: %v", q, err)
		}
		_, _ = Exec(g, qp)
	}
}

// TestCoverageSemanticIndexSlice drives the semantic checker's index and slice branches.
func TestCoverageSemanticIndexSlice(t *testing.T) {
	g := fixture(t)
	for _, q := range []string{
		`RETURN [1,2,3][0]`, `RETURN [1,2,3][..2]`, `RETURN [1,2,3][1..]`,
		`MATCH (n) RETURN n['age'][0] IS NULL`,
		`WITH [[1,2],[3,4]] AS m WITH m[1][0..1] AS r RETURN r`,
	} {
		qp, err := Parse(q)
		if err != nil {
			t.Fatalf("parse %q: %v", q, err)
		}
		_, _ = Exec(g, qp)
	}
}

// TestCoverageDateParseBranches exercises date/time string parsing across compact and
// offset forms to reach the remaining parse branches.
func TestCoverageDateParseBranches(t *testing.T) {
	for _, s := range []string{
		"20210305T102030", "2021-03", "2021", "2021W11", "2021-W11-4",
		"2021-03-05T10:20:30+02:00", "2021-03-05T10:20:30-08:00",
	} {
		parseDate(s)
		parseLocalDateTime(s)
		parseClockString(s, false)
		parseCompactClock(s, true)
	}
}
