package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The results are those of Neo4j 2026.11.
func TestDurationsBetweenDates(t *testing.T) {
	for expression, want := range map[string]string{
		// The months are counted from the first value, and then the days.
		"between(date('2020-02-29'), date('2020-09-25'))":                 "P6M27D",
		"between(date('2020-03-28'), date('2020-10-26'))":                 "P6M28D",
		"between(date('2020-03-28'), localdatetime('2020-02-29T00:00'))":  "P-28D",
		"between(date('2020-01-31'), date('2019-12-31'))":                 "P-1M",
		"between(date('2020-01-31'), date('2020-02-29'))":                 "P29D",
		"between(localdatetime('2020-01-31T12:00'), date('2020-03-01'))":  "P29DT12H",
		"between(date('2020-02-29'), localdatetime('2021-02-28T03:30'))":  "P11M30DT3H30M",
		"between(date('2020-02-29'), date('0001-01-01'))":                 "P-2019Y-1M-28D",
		"between(date('0001-01-01'), date('9999-12-31'))":                 "P9998Y11M30D",
		"between(date('-999999999-01-01'), date('+999999999-01-01'))":     "P1999999998Y",
		"inMonths(date('2020-01-31'), localdatetime('0001-01-01T00:00'))": "P-2019Y",
		// A day is a day of the calendar, also if a clock changes in it.
		"between(datetime('2020-03-28T12:00[Europe/Rome]'), datetime('2020-03-29T12:00[Europe/Rome]'))":    "P1D",
		"inDays(datetime('2020-03-28T12:00[Europe/Rome]'), datetime('2020-03-29T12:00[Europe/Rome]'))":     "P1D",
		"inDays(datetime('2020-10-24T12:00[Europe/Rome]'), datetime('2020-10-25T11:30[Europe/Rome]'))":     "PT0S",
		"between(datetime('2020-03-29T01:30[Europe/Rome]'), datetime('2020-08-19T10:20:30[Europe/Rome]'))": "P4M21DT8H50M30S",
		"between(date('2020-08-19'), datetime('2020-03-29T01:30[Europe/Rome]'))":                           "P-4M-20DT-21H-30M",
		"between(datetime('2020-03-29T01:30[Europe/Rome]'), date('2019-01-31'))":                           "P-1Y-1M-28DT-1H-30M",
		// A time has no day.
		"between(datetime('2020-03-29T01:30[Europe/Rome]'), time('23:59:59-05:00'))":  "PT28H29M59S",
		"inDays(datetime('2020-03-29T01:30[Europe/Rome]'), time('23:59:59-05:00'))":   "P1D",
		"inMonths(datetime('2020-03-29T01:30[Europe/Rome]'), time('23:59:59-05:00'))": "PT0S",
	} {
		result, err := Exec(graph.New(), mustParse(t, "RETURN toString(duration."+expression+") AS x"))
		if err != nil {
			t.Errorf("%s: %v", expression, err)
		} else if got := result.Rows[0][0]; got != want {
			t.Errorf("%s is %v, want %s", expression, got, want)
		}
	}
}
