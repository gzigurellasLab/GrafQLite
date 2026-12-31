package cypher

import (
	"errors"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// The texts and the causes are those of Neo4j 2026.x.
func TestWrongDatesAndTimesAreExplained(t *testing.T) {
	const (
		argument = "argument"
		wrong    = "type"
		syntax   = "syntax"
	)
	for _, tc := range []struct{ expression, kind, message, code, cause string }{
		{"date('x')", syntax, "Text cannot be parsed to a Date\n\"x\"\n ^", "22007", "22N36 Cannot parse 'x' as a Date."},
		{"localdatetime('2020-01-01T10Z')", syntax, "Text cannot be parsed to a LocalDateTime", "22007", "22N36 Cannot parse '2020-01-01T10Z' as a LocalDateTime."},
		{"datetime('2020-1T10')", syntax, "Hint, year+month needs to have two digits", "22007", "22N35 Cannot parse '2020-1T10' as a DATE."},
		{"date('2020-02-30')", syntax, "Invalid date 'FEBRUARY 30'", "22000", "22N11 Invalid argument: cannot process '2020-02-30'."},
		{"date('2020-W60')", syntax, "Invalid value for WeekOfWeekBasedYear (valid values 1 - 52/53): 60", "22000", "22N11 Invalid argument: cannot process '2020-W60'."},
		{"date('2021-W53-1')", argument, "Year 2021 does not contain 53 weeks.", "22007", "22N03 Expected 'week of year 2021' to be of type INTEGER and in the range 1 to 52 but found 53."},
		{"time('10:00[Europe/Rome]')", argument, "Using a named time zone", "22007", "22N13 Specified time zones must include a date component."},
		{"time('10:00-19:70')", argument, "Zone offset hours not in valid range: value -19 is not in the range -18 to 18", "22007", "22N11 Invalid argument: cannot process 'timezone'."},
		{"time('10:00-01:70')", argument, "Zone offset minutes not in valid range: value -70 is not in the range -59 to 59", "22007", "22N11 "},
		{"time('10:00+18:30')", argument, "Zone offset not in valid range: -18:00 to +18:00", "22007", "22N11 "},
		{"datetime('2020-01-01T10:00[Europe/Foo]')", syntax, "Text 'Europe/Foo' could not be parsed at index 0\n\"Europe/Foo\"\n ^", "22000", "22N11 Invalid argument: cannot process 'Europe/Foo'."},
		{"datetime('2020-01-01T10:00+01:00[Europe/London]')", argument, "Timezone and offset do not match", "22003", "22N04 Invalid input '+01:00' for 2020-01-01T10:00[Europe/London]. Expected 'Z'."},
		{"date({})", argument, "At least one temporal unit must be specified.", "22007", "22N30 "},
		{"date({foo: 1, bar: 2})", argument, "No such field: bar", "22007", "22N12 Invalid argument: cannot process 'bar'."},
		{"date({month: 1})", argument, "year must be specified", "22007", "22N12 Invalid argument: cannot process 'year'."},
		{"time({hour: 1, millisecond: 1})", argument, "subsecond cannot be specified without minute", "22007", "22N12 "},
		{"date({year: 2020, day: 1, week: 1})", wrong, "Cannot assign day to week date.", "22G05", "22N40 Cannot assign 'day' of a week date."},
		{"date({year: 2020, day: 1, quarter: 1})", wrong, "Cannot assign quarter to calendar date.", "22G05", "22N40 "},
		{"date({year: 2020, hour: 4})", wrong, "Not supported: hour", "22G05", "22N40 Cannot assign 'hour' of a DATE."},
		{"date({year: [1]})", wrong, "Cannot assign year of a LIST<INTEGER>.", "22G06", "22N40 Cannot assign 'year' of a LIST<INTEGER>."},
		{"datetime({year: 2020, timezone: 5})", wrong, "Cannot assign timezone of a INTEGER.", "22G06", "22N40 "},
		{"date({year: 2021, month: 2, day: 29})", argument, "Invalid date 'February 29' as '2021' is not a leap year", "22007", "22N11 Invalid argument: cannot process 'day'."},
		{"date({year: 2020, month: 1, day: 99})", argument, "Invalid value for DayOfMonth (valid values 1 - 28/31): 99", "22007", "22N11 "},
		{"time({hour: 1, minute: 1, second: 1, millisecond: 1000})", argument, "Invalid value for Millisecond: 1000", "22007", "22N03 Expected 'Millisecond' to be of type INTEGER and in the range 0 to 999 but found 1000."},
		{"date({date: 'a'})", argument, `Cannot construct date from: String("a")`, "22007", "22N25 Cannot construct a DATE from 'a'."},
		{"localdatetime({datetime: 1})", argument, "Cannot construct local date time from: Long(1)", "22007", "22N25 Cannot construct a LOCAL DATETIME from 1."},
		{"localtime({time: date('2020-01-01')})", wrong, "Cannot get the time of: 2020-01-01", "22G05", "22N15 Cannot read the specified 'LOCAL TIME' component from 2020-01-01."},
		{"datetime({epochSeconds: 1, date: date()})", argument, "epochSeconds cannot be selected together with date or time.", "22007", "22N14 Cannot select both epochSeconds and date or time."},
		{"datetime({epochMillis: 1, time: time()})", argument, "time cannot be selected together with datetime or epochSeconds or epochMillis.", "22007", "22N14 "},
		{"datetime.truncate('hour', date('2020-01-01'))", wrong, "Cannot truncate 2020-01-01 to date time with a time based unit.", "22G05", "22N15 "},
	} {
		err := runErr(t, fixture(t), "RETURN "+tc.expression)
		if err == nil || !strings.Contains(err.Error(), tc.message) {
			t.Errorf("%s: error %v, want %q", tc.expression, err, tc.message)
			continue
		}
		kinds := map[string]bool{
			argument: errors.As(err, new(*ArgumentError)), wrong: errors.As(err, new(*TypeError)), syntax: errors.As(err, new(*SyntaxError)),
		}
		if !kinds[tc.kind] {
			t.Errorf("%s: %T is not a %s error", tc.expression, err, tc.kind)
		}
		status := gqlstatus.Of(err)
		if status == nil || status.Code != tc.code || status.Cause == nil {
			t.Errorf("%s: status %+v, want %s", tc.expression, status, tc.code)
		} else if cause := status.Cause.Code + " " + status.Cause.Message; !strings.HasPrefix(cause, tc.cause) {
			t.Errorf("%s: cause %q, want %q", tc.expression, cause, tc.cause)
		}
	}
}
