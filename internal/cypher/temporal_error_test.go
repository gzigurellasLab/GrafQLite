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
	testExplainedErrors(t, []explainedError{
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
	})
}

func TestWrongDurationsAndTemporalCallsAreExplained(t *testing.T) {
	const (
		argument   = "argument"
		wrong      = "type"
		syntax     = "syntax"
		arithmetic = "arithmetic"
		call       = "call"
		overflow   = "22N28 The result of the operation 'duration()' has caused an overflow."
	)
	testExplainedErrors(t, []explainedError{
		{"duration('P')", syntax, "Text cannot be parsed to a Duration\n\"P\"\n ^", "22007", "22N36 Cannot parse 'P' as a Duration."},
		{"duration('PT1.1234567891S')", syntax, "Text cannot be parsed to a Duration\n\"PT1.1234567891S\"", "22007", "22N36 "},
		{"duration('P2012-13-40')", argument, "months is out of range: 13", "22007", "22N03 Expected 'month' to be of type INTEGER and in the range 1 to 12 but found 13."},
		{"duration('PT25:00')", argument, "hours out of range: 25", "22007", "22N03 Expected 'hours' to be of type INTEGER and in the range 0 to 24 but found 25."},
		{"duration('-P99999999999999999999D')", argument, "Value was 99999999999999999999", "22015", overflow},
		{"duration({weeks: 9223372036854775807})", argument, "Value was weeks=9223372036854775807, days=0", "22015", overflow},
		{"duration({weeks: 1e19})", argument, "Value was 7.0E19", "22015", overflow},
		{"duration({seconds: null})", argument, "At least one temporal unit must be specified.", "22007", "22N30 "},
		{"duration({days: 1, foo: 1})", argument, "Unknown field: foo", "22G0I", ""},
		{"duration({years: 'x'})", wrong, "Cannot assign years of a STRING.", "22G08", "22N40 Cannot assign 'years' of a STRING."},
		{"duration('P1D') * 1e300", argument, "Value was 1.0E300", "22015", "22N28 The result of the operation '*' has caused an overflow."},
		{"duration({seconds: 9223372036854775807}) + duration('PT1S')", argument, "Can not add duration PT2562047788015215H30M7S and PT1S without causing overflow.", "22015", "22N28 The result of the operation '+'"},
		{"duration({seconds: 9223372036854689408}) * 2", argument, "Can not multiply duration PT2562047788015191H30M8S with Long(2) without causing overflow.", "22015", "22N28 The result of the operation '*'"},
		{"date('2020-01-01') - duration({years: 9999999999})", arithmetic, "Invalid value for Year (valid values -999999999 - 999999999): -9999997979", "22003", "22N28 The result of the operation '-'"},
		{"date('2020-01-01') + duration({days: 9999999999999})", arithmetic, "Invalid value for EpochDay (valid values -365243219162 - 365241780471): 10000000018261", "22003", "22N28 "},
		{"date.truncate('hour', date('2020-01-01'))", wrong, "Unit too small for truncation: Hours", "22G05", "22N15 Cannot read the specified 'Hours' component from 2020-01-01."},
		{"time.truncate('weekYear', time())", wrong, "Unit is too large to be used for truncation", "22000", "22N11 Invalid argument: cannot process 'WeekBasedYears'."},
		{"date().hour", wrong, "Unsupported field: HourOfDay", "22000", "22N11 Invalid argument: cannot process 'HourOfDay'."},
		{"date('2020-01-01').timezone", wrong, "Cannot get the time zone of: 2020-01-01", "22G05", "22N15 Cannot read the specified 'ZONED TIME/ZONED DATETIME' component from 2020-01-01."},
		{"date('2020-01-01').epochSeconds", wrong, "Epoch not supported.", "22G05", "22N15 Cannot read the specified 'epochSeconds' component from 2020-01-01."},
		{"duration('P1D').foo", wrong, "No such field: foo", "22G05", "22N15 Cannot read the specified 'foo' component from DURATION."},
		{"datetime.fromepoch(1, -1)", argument, "Invalid nanosecond: -1", "22007", "22N03 "},
		{"date(1)", call, "Invalid call signature for DateFunction: Provided input was [Long(1)]", "42001",
			"42I51 The procedure or function date() must have the signature: date(input = DEFAULT_TEMPORAL_ARGUMENT :: ANY) :: DATE."},
		{"duration.inDays(date('2020-01-01'), 'a')", call, `Invalid call signature for Between: Provided input was [2020-01-01, String("a")]`, "42001",
			"42I51 The procedure or function duration.inDays() must have the signature: duration.inDays(from :: ANY, to :: ANY) :: DURATION."},
		{"datetime.truncate('hour', 1)", call, `Invalid call signature for Truncate: Provided input was [String("hour"), Long(1), NO_VALUE]`, "42001", "42I51 "},
		{"time.realtime(1.5)", call, "Invalid call signature for Now: Provided input was [Double(1.500000e+00)]", "42001", "42I51 "},
	})
}

func TestWrongTemporalCallHasTheDefaultsOfItsVersion(t *testing.T) {
	err := runErr(t, fixture(t), "CYPHER 25 RETURN date(1)")
	want := `Invalid call signature for DateFunction: Provided input was [Long(1), String("DEFAULT_TEMPORAL_ARGUMENT")]`
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("error %v, want %q", err, want)
	}
}

// explainedError is an expression with the type and the text of its error, and
// the status of GQL with its cause.
type explainedError struct{ expression, kind, message, code, cause string }

func testExplainedErrors(t *testing.T, cases []explainedError) {
	t.Helper()
	for _, tc := range cases {
		query := tc.expression
		if !strings.HasPrefix(query, "CYPHER") {
			query = "RETURN " + query
		}
		err := runErr(t, fixture(t), query)
		if err == nil || !strings.Contains(err.Error(), tc.message) {
			t.Errorf("%s: error %v, want %q", tc.expression, err, tc.message)
			continue
		}
		kinds := map[string]bool{
			"argument": errors.As(err, new(*ArgumentError)), "type": errors.As(err, new(*TypeError)), "syntax": errors.As(err, new(*SyntaxError)),
			"arithmetic": errors.As(err, new(*ArithmeticError)), "call": errors.As(err, new(*CallError)),
			"semantic": errors.As(err, new(*SemanticError)),
		}
		if !kinds[tc.kind] {
			t.Errorf("%s: %T is not a %s error", tc.expression, err, tc.kind)
		}
		status := gqlstatus.Of(err)
		if status == nil || status.Code != tc.code || (status.Cause == nil) != (tc.cause == "") {
			t.Errorf("%s: status %+v, want %s", tc.expression, status, tc.code)
		} else if tc.cause == "" {
			continue
		} else if cause := status.Cause.Code + " " + status.Cause.Message; !strings.HasPrefix(cause, tc.cause) {
			t.Errorf("%s: cause %q, want %q", tc.expression, cause, tc.cause)
		}
	}
}
