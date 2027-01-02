package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The results and the errors are those of Neo4j 2026.11.
func TestDayOfTheYearZero(t *testing.T) {
	for expression, want := range map[string]string{
		"date({ordinalDay: 60})":                        "0000-02-29",
		"date({ordinalDay: 366})":                       "0000-12-31",
		"localdatetime({ordinalDay: 1})":                "0000-01-01T00:00:00",
		"datetime({ordinalDay: 1, timezone: '+05:00'})": "0000-01-01T00:00:00+05:00",
	} {
		if got := run(t, graph.New(), "RETURN toString("+expression+") AS x").Rows[0][0]; got != want {
			t.Errorf("%s: got %v, want %s", expression, got, want)
		}
	}
	for _, expression := range []string{"datetime({ordinalDay: 1, hour: 3})", "date({month: 2})", "date({week: 2})"} {
		wantText(t, runErr(t, graph.New(), "RETURN "+expression).Error(), "cypher: year must be specified")
	}
}

func TestScaledNegativeDurations(t *testing.T) {
	for expression, want := range map[string]string{
		"duration('PT-1.5S') * 1.1":                                                 "PT-1.650000001S",
		"duration({nanoseconds: -281753}) * 1.1":                                    "PT-0.000309929S",
		"duration({milliseconds: -35, years: -1.09, hours: 2}) * 0.5":               "P-6M-16DT-9H-27M-42.857500003S",
		"duration({minutes: 771937, milliseconds: -88397, nanoseconds: -1.78}) / 3": "PT4288H31M50.534333333S",
		"duration({years: 1.86, milliseconds: -741731, microseconds: 5}) / 0.7":     "P2Y7M25DT46H42M23.984292864S",
		"duration('PT-1.5S') * 2":                                                   "PT-3S",
	} {
		if got := run(t, graph.New(), "RETURN toString("+expression+") AS x").Rows[0][0]; got != want {
			t.Errorf("%s: got %v, want %s", expression, got, want)
		}
	}
}
