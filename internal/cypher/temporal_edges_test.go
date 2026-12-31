package cypher

import "testing"

// Values of dates and times at the edges, compared with Neo4j 5.26 and 2026.11.
func TestTemporalValuesAtTheEdges(t *testing.T) {
	g := fixture(t)
	summer := "datetime('2024-07-27T02:30[Europe/Rome]')"
	for expression, want := range map[string]string{
		"time(" + summer + ").timezone":  "'+02:00'",
		"toString(time(" + summer + "))": "'02:30:00+02:00'",
		// A time has no date that could change its offset.
		"duration.between(time(" + summer + "), datetime('2024-02-29T05:59:59.5+02:00'))": "duration('PT3H29M59.5S')",
		"time.truncate('hour', " + summer + ").timezone":                                  "'+02:00'",
		"datetime('1969-12-31T23:59:59.5Z').epochSeconds":                                 "0",
		"datetime('1969-12-31T00:00:00.5+03:00').epochSeconds":                            "-97199",
		"datetime('1969-12-31T00:00:00+03:00').epochSeconds":                              "-97200",
		"datetime('1969-12-31T23:59:59.5Z').epochMillis":                                  "-500",
		"datetime('1969-12-31T23:59:58.0001Z').epochSeconds":                              "-2",
		"datetime('1970-01-01T00:00:01.5Z').epochSeconds":                                 "1",
	} {
		row := run(t, g, "RETURN "+expression+" AS got, "+want+" AS want").Rows[0]
		if got, want := ValueText(row[0]), ValueText(row[1]); got != want {
			t.Errorf("%s gives %s, want %s", expression, got, want)
		}
	}
}

func TestDateIgnoresAnIncompleteDay(t *testing.T) {
	g := fixture(t)
	for sum, want := range map[string]string{
		"- duration({hours: 24, milliseconds: -5})":           "1969-12-29",
		"+ duration({hours: 24, milliseconds: -5})":           "1969-12-29",
		"- duration({weeks: 1, hours: 24, milliseconds: -5})": "1969-12-22",
		"+ duration({hours: -24, milliseconds: 5})":           "1969-12-28",
		"- duration({hours: -24, milliseconds: 5})":           "1969-12-30",
		"+ duration({hours: 24})":                             "1969-12-30",
		"- duration({seconds: 1})":                            "1969-12-29",
		"+ duration({hours: -23})":                            "1969-12-29",
	} {
		if got := run(t, g, "RETURN toString(date('1969-12-29') "+sum+")").Rows[0][0]; got != want {
			t.Errorf("%s gives %v, want %s", sum, got, want)
		}
	}
}
