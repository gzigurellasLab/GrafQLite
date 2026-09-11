package cypher

import (
	"testing"
)

// TestCoverageDurationParseBranches feeds a broad set of malformed and edge-case ISO-8601
// duration strings so each state-machine branch in parseDuration is executed.
func TestCoverageDurationParseBranches(t *testing.T) {
	inputs := []string{
		"P1Z", "PY2M", "P1Y2Z", "PTT1H", "P1YT1HT2H", "PT1:30", "PT1:2:3:4",
		"PT::30", "PT1:", "PD-1DT5S", "P-1.5M", "PT90S.", "PT1S+2", "P1Y2MT",
		"P", "PT", "PT1H2M3S4X", "PT01:02:03.987654321", "P-1YT-2H", "PT-.5S",
		"PWD", "P1W2D3DT4H", "-PT5S", "PT5.-S", "PT+5S",
	}
	for _, s := range inputs {
		parseDuration(s) // result irrelevant; we need each branch executed
	}
}

// TestCoverageTemporalStringEdgeCases exercises datetime/date/time string parsing edge
// branches (compact numbers, offsets, trailing junk).
func TestCoverageTemporalStringEdgeCases(t *testing.T) {
	inputs := []string{
		"20210305", "2021-03-05T10:20", "2021-03-05t10:20:30z", "2021-13-40",
		"2021-03-05T25:61:61", "2021-03-05X", "+2021-03-05", "2021-03-05T10:20:30.123456789012Z",
	}
	for _, s := range inputs {
		parseDateTimeString(s) // result irrelevant; exercise branches
	}
}

// TestCoverageParseClockEdgeCases exercises the clock parser's fractional and bounds
// handling across more shapes.
func TestCoverageParseClockEdgeCases(t *testing.T) {
	valid := []string{"23:59:59", "12:34:56.1", "12:34:56.12345"}
	for _, s := range valid {
		if _, _, _, _, ok := parseClock(s); !ok {
			t.Fatalf("parseClock(%q) should succeed", s)
		}
	}
	bad := []string{"99:00", "12:61", "12:34:60", "1.2", "", "0:5"}
	for _, s := range bad {
		if _, _, _, _, ok := parseClock(s); ok {
			t.Fatalf("parseClock(%q) should fail", s)
		}
	}
}
