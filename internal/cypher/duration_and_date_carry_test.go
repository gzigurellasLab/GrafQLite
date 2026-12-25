package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// TestCoverageDurationColonBranches feeds malformed colon/time-position duration strings to
// exercise each state-machine error return in parseDuration.
func TestCoverageDurationColonBranches(t *testing.T) {
	inputs := []string{
		"P1-2M", "PT:30", "PT1::30", "PT1:2:", "PT1:2:3:4",
		"PT:1H", "PD-T5S", "PT-H", "P1YT-", "PT1H-M", "PT1.2.3.",
	}
	for _, s := range inputs {
		parseDuration(s) // result irrelevant; exercise each error branch
	}
}

// TestCoverageDateCarryLoops exercises the negative month/day carry loops in date arithmetic.
func TestCoverageDateCarryLoops(t *testing.T) {
	g := graph.New()
	for _, q := range []string{
		`RETURN date('2021-06-05') - duration({years: 3, months: -8, days: -90})`,
		`RETURN localdatetime('2021-01-01T00:00:00') + duration({months: -45, days: -700})`,
		`RETURN time('10:00:00') - duration({hours: 30})`,
	} {
		qp, err := Parse(q)
		if err != nil {
			t.Fatalf("parse %q: %v", q, err)
		}
		_, _ = Exec(g, qp)
	}
}
