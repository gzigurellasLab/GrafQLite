package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestErrorsOfTemporalAndUUIDArguments(t *testing.T) {
	const pattern, call = "A pattern can only be used in conjunction with a `STRING` input.", "Invalid call signature for "
	for expression, want := range map[string][3]string{
		"date('a', l[0])":                    {"type", "Can't coerce `Long(1)` to String", "22N37"},
		"time(l[0], 'HH')":                   {"call", pattern, ""},
		"duration({a: 1}, l[1])":             {"call", pattern, ""},
		"duration(l[0], 'PT')":               {"call", call + "DurationFunction: Provided input was [Long(1), String(\"PT\")]", "42I51"},
		"date.truncate(l[0], date())":        {"type", "Can't coerce `Long(1)` to String", "22N37"},
		"date.truncate('day', date(), l[0])": {"type", "Can't coerce `Long(1)` to Map", "22N37"},
		"datetime.fromepoch(l[2], l[1])":     {"type", "Can't coerce `String(\"%\")` to Number", "22N37"},
		"format(l[1])":                       {"type", "Invalid input for function 'format()': Expected to be Duration, Date, Time, LocalTime, LocalDateTime or DateTime, got: \"%\".", "22N01"},
		"format(date(), l[0])":               {"type", "Expected a string value for `format`, but got: Long(1); consider converting it to a string with toString().", "22N01"},
		"uuid(l[0])":                         {"type", "Expected a string value for `uuid`, but got: Long(1); consider converting it to a string with toString().", "22N01"},
		"uuid(l[1])":                         {"argument", "The argument `input` in the `uuid()` function must be a valid uuid string.", "22N04"},
		"uuid(l[0], l[1])":                   {"type", "uuid() requires integers", "22N01"},
		"uuid.mostSignificantBits(l[0])":     {"type", "uuid.mostSignificantBits() requires a uuid", "22N01"},
		"datetime(date('2020-01-02'))":       {"type", "Cannot select datetime from: 2020-01-02", "22N15"},
		"datetime(localtime('10:00'))":       {"type", "Cannot select datetime from: 10:00:00", "22N15"},
	} {
		code := map[string]string{"22N37": "22G03", "22N01": "22N38", "22N04": "22N38", "42I51": "42001", "22N15": "22G05", "": "53N33"}[want[2]]
		testExplainedErrors(t, []explainedError{{"CYPHER 25 WITH [1, '%', 1.5] AS l RETURN " + expression, want[0], want[1], code, want[2]}})
	}
}

func TestShortUUID(t *testing.T) {
	for text, want := range map[string]string{
		"1-2-3-4-5":         "00000001-0002-0003-0004-000000000005",
		"123456789-1-1-1-1": "23456789-0001-0001-0001-000000000001",
		"0-0-0-ABCDE-0":     "00000000-0000-0000-bcde-000000000000",
	} {
		if got := run(t, graph.New(), "CYPHER 25 RETURN toString(uuid('"+text+"'))").Rows[0][0]; got != want {
			t.Errorf("%s = %v, want %s", text, got, want)
		}
	}
	for _, text := range []string{"", "1-2-3-4", "1-2-3-4-5-6", "1-2-3-4-", "1-2-3-4-g", "00000001-0002-0003-0004-0000000000005"} {
		if err := runErr(t, graph.New(), "CYPHER 25 RETURN uuid('"+text+"')"); err == nil {
			t.Errorf("%s is valid", text)
		}
	}
}
