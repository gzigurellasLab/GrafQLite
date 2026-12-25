package cypher

import (
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/agentable/go-intl/datetimeformat"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// TestBarePatternSubquery verifies the compact subquery form where a bare
// pattern body is treated as an implicit MATCH, e.g. exists { (n)-->() }.
func TestBarePatternSubquery(t *testing.T) {
	g := graph.New()
	if _, err := g.AddNode([]string{"Person"}, graph.Properties{"name": "Alice"}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddNode([]string{"Person"}, graph.Properties{"name": "Bob"}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddRel("KNOWS", 0, 1, nil); err != nil {
		t.Fatal(err)
	}
	res := run(t, g, `MATCH (n:Person) WHERE EXISTS { (n)-[:KNOWS]->() } RETURN n.name AS who`)
	got := col(res, 0)
	if len(got) != 1 || got[0] != "Alice" {
		t.Errorf("bare-pattern exists subquery: got %#v want [Alice]", got)
	}
}

// TestConversionCoercion verifies toInteger/toFloat/toBoolean coerce inputs the
// way Neo4j does, including truncation and null passthrough.
func TestConversionCoercion(t *testing.T) {
	g := fixture(t)
	if got := col(run(t, g, `RETURN toInteger(25.7)`), 0)[0]; got != int64(25) {
		t.Errorf("toInteger(25.7): got %#v want 25", got)
	}
	if got := col(run(t, g, `RETURN toInteger("-12")`), 0)[0]; got != int64(-12) {
		t.Errorf(`toInteger("-12"): got %#v want -12`, got)
	}
	if got := col(run(t, g, `RETURN toInteger(7), toInteger(true), toInteger(false)`), 0); !reflect.DeepEqual(got, []any{int64(7)}) {
		t.Errorf("toInteger integer passthrough = %#v, want [7]", got)
	}
	if got := run(t, g, `RETURN toInteger(7), toInteger(true), toInteger(false)`).Rows[0]; !reflect.DeepEqual(got, []any{int64(7), int64(1), int64(0)}) {
		t.Errorf("toInteger integer/boolean conversions = %#v, want [7, 1, 0]", got)
	}
	if got := col(run(t, g, `RETURN toFloat("3.5")`), 0)[0]; got != 3.5 {
		t.Errorf(`toFloat("3.5"): got %#v want 3.5`, got)
	}
	floatRanges := run(t, g, `RETURN toFloat("1e309"), toFloat("-1e309"), toFloat("1e-9999"), toFloat("-1e-9999"), toFloatOrNull("1e309")`)
	if row := floatRanges.Rows[0]; len(row) != 5 || row[0] != math.Inf(1) || row[1] != math.Inf(-1) || row[2] != float64(0) || !math.Signbit(row[3].(float64)) || row[4] != math.Inf(1) {
		t.Errorf("toFloat overflow/underflow coercions = %#v", row)
	}
	if row := run(t, g, `RETURN toFloat(1.5), toFloat(3), toFloat(null), toFloat("0x1p2")`).Rows[0]; !reflect.DeepEqual(row, []any{float64(1.5), float64(3), nil, float64(4)}) {
		t.Errorf("toFloat numeric and hexadecimal conversions = %#v", row)
	}
	if row := run(t, g, `RETURN toFloatOrNull([1]), toBooleanOrNull(1.5), toBooleanOrNull(true), toBooleanOrNull("false")`).Rows[0]; !reflect.DeepEqual(row, []any{nil, nil, true, false}) {
		t.Errorf("null-safe conversion values = %#v, want [null, null, true, false]", row)
	}
	for _, query := range []string{`RETURN toFloat()`, `RETURN toFloatOrNull()`, `RETURN toBooleanOrNull()`} {
		if _, err := Exec(g, mustParse(t, query)); err == nil {
			t.Errorf("wrong-arity null-safe conversion succeeded: %s", query)
		}
	}
	if _, err := Exec(g, mustParse(t, `RETURN toFloat([1])`)); err == nil {
		t.Error("toFloat list unexpectedly succeeded")
	}
	if got := col(run(t, g, `RETURN toBoolean(1)`), 0)[0]; got != true {
		t.Errorf("toBoolean(1): got %#v want true", got)
	}
	if got := col(run(t, g, `RETURN toBoolean(0)`), 0)[0]; got != false {
		t.Errorf("toBoolean(0): got %#v want false", got)
	}
	if got := col(run(t, g, `RETURN toInteger(null)`), 0)[0]; got != nil {
		t.Errorf("toInteger(null): got %#v want null", got)
	}
	if _, err := Exec(g, mustParse(t, `RETURN toInteger("9223372036854775808")`)); err == nil || !strings.Contains(err.Error(), "is too large") {
		t.Errorf("toInteger over-range string error = %v, want too-large error", err)
	}
	if _, err := Exec(g, mustParse(t, `RETURN toInteger("9223372036854775807.9")`)); err == nil || !strings.Contains(err.Error(), "is too large") {
		t.Errorf("toInteger over-range decimal error = %v, want too-large error", err)
	}
	if _, err := Exec(g, mustParse(t, `RETURN toInteger("-9223372036854775808.9")`)); err == nil || !strings.Contains(err.Error(), "is too large") {
		t.Errorf("toInteger under-range decimal error = %v, want too-large error", err)
	}
	if got := run(t, g, `RETURN toInteger("9223372036854775807.0"), toInteger("-9223372036854775808.0")`).Rows[0]; !reflect.DeepEqual(got, []any{int64(1<<63 - 1), int64(-1 << 63)}) {
		t.Errorf("toInteger decimal INTEGER endpoints = %#v, want int64 endpoints", got)
	}
	if _, err := Exec(g, mustParse(t, `RETURN toInteger("1e9999")`)); err == nil || !strings.Contains(err.Error(), "is too large") {
		t.Errorf("toInteger overflowing exponent error = %v, want too-large error", err)
	}
	if got := run(t, g, `RETURN toInteger("Infinity"), toInteger("-Infinity"), toInteger("NaN"), toInteger("0x1p2")`).Rows[0]; !reflect.DeepEqual(got, []any{nil, nil, nil, nil}) {
		t.Errorf("toInteger non-decimal/non-finite strings = %#v, want all null", got)
	}
	if got := col(run(t, g, `RETURN toIntegerOrNull("9223372036854775808")`), 0)[0]; got != nil {
		t.Errorf("toIntegerOrNull over-range string = %#v, want null", got)
	}
	if got := col(run(t, g, `RETURN toInteger("NaN")`), 0)[0]; got != nil {
		t.Errorf("toInteger NaN string = %#v, want null", got)
	}
	if _, err := Exec(g, mustParse(t, `RETURN toInteger([1])`)); err == nil {
		t.Error("toInteger list unexpectedly succeeded")
	}
	if _, err := Exec(g, mustParse(t, `RETURN toInteger()`)); err == nil {
		t.Error("toInteger with no arguments unexpectedly succeeded")
	}
	if _, err := Exec(g, mustParse(t, `RETURN toIntegerOrNull()`)); err == nil {
		t.Error("toIntegerOrNull with no arguments unexpectedly succeeded")
	}
	if got := run(t, g, `RETURN toInteger(1e100), toInteger(-1e100)`).Rows[0]; !reflect.DeepEqual(got, []any{int64(1<<63 - 1), int64(-1 << 63)}) {
		t.Errorf("toInteger float saturation = %#v, want int64 endpoints", got)
	}
	malformed := run(t, g, `RETURN toInteger("42tail"), toIntegerOrNull("42tail"), toFloat("3.5tail"), toFloatOrNull("3.5.1"), toInteger("2.9"), toInteger("-2.9")`)
	if want := []any{nil, nil, nil, nil, int64(2), int64(-2)}; !reflect.DeepEqual(malformed.Rows[0], want) {
		t.Errorf("numeric conversions accepted malformed input or mishandled decimal strings: got %#v want %#v", malformed.Rows[0], want)
	}
	if got := col(run(t, g, `RETURN toString(123)`), 0)[0]; got != "123" {
		t.Errorf(`toString(123): got %#v want "123"`, got)
	}
}

// TestFormatFunction covers Neo4j's Cypher 25 temporal format patterns.
func TestFormatFunction(t *testing.T) {
	g := fixture(t)
	cases := []struct {
		q    string
		want any
	}{
		{`CYPHER 25 RETURN format(date('1986-11-18'), 'MM/dd/yyyy')`, "11/18/1986"},
		{`CYPHER 25 RETURN format(date('2024-01-02'), 'EEE')`, "Tue"},
		{`CYPHER 25 RETURN format(date('2024-01-02'), 'EEEE')`, "Tuesday"},
		{`CYPHER 25 RETURN format(date('2024-01-02'), 'EEEEE')`, "T"},
		{`CYPHER 25 RETURN format(date('2024-01-02'), 'e')`, "3"},
		{`CYPHER 25 RETURN format(date('2024-01-02'), 'ee')`, "03"},
		{`CYPHER 25 RETURN format(date('2024-01-02'), 'eeee')`, "Tuesday"},
		{`CYPHER 25 RETURN format(date('2024-01-02'), 'eeeee')`, "T"},
		{`CYPHER 25 RETURN format(date('2024-01-04'), 'D')`, "4"},
		{`CYPHER 25 RETURN format(date('2024-01-04'), 'DD')`, "04"},
		{`CYPHER 25 RETURN format(date('2024-01-04'), 'DDD')`, "004"},
		{`CYPHER 25 RETURN format(date('2024-01-02'), 'c')`, "3"},
		{`CYPHER 25 RETURN format(date('2024-01-02'), 'ccc')`, "Tue"},
		{`CYPHER 25 RETURN format(date('2024-01-02'), 'cccc')`, "Tuesday"},
		{`CYPHER 25 RETURN format(date('2024-01-02'), 'ccccc')`, "T"},
		{`CYPHER 25 RETURN format(time('00:00'), 'B')`, "midnight"},
		{`CYPHER 25 RETURN format(time('12:00'), 'BBBB')`, "noon"},
		{`CYPHER 25 RETURN format(time('09:00'), 'BBBBB')`, "in the morning"},
		{`CYPHER 25 RETURN format(date('1986-11-18'), 'g')`, "46752"},
		{`CYPHER 25 RETURN format(date({year: -1, month: 1, day: 4}), 'uuuu')`, "-0001"},
		{`CYPHER 25 RETURN format(date({year: -1, month: 1, day: 4}), 'uuu')`, "-001"},
		{`CYPHER 25 RETURN format(date({year: 0, month: 1, day: 4}), 'yyyy')`, "0001"},
		{`CYPHER 25 RETURN format(date('+10000-01-04'), 'uuuu')`, "+10000"},
		{`CYPHER 25 RETURN format(date('+10000-01-04'), 'uuu')`, "10000"},
		{`CYPHER 25 RETURN format(date('2024-01-02'), 'YYYYY')`, "02024"},
		{`CYPHER 25 RETURN format(date('+10000-01-02'), 'YYYY')`, "+10000"},
		{`CYPHER 25 RETURN format(datetime('1986-11-18T06:04:45.123456789+01:00[Europe/Berlin]'), 'MM/dd/yyyy HH:mm:ss.SSS XXX')`, "11/18/1986 06:04:45.123 +01:00"},
		{`CYPHER 25 RETURN format(datetime('1986-11-18T06:04:45.123456789+01:00[Europe/Berlin]'), "EEEE, MMMM d, G uuuu")`, "Tuesday, November 18, AD 1986"},
		{`CYPHER 25 RETURN format(datetime('1986-11-18T06:04:45.123456789+01:00[Europe/Berlin]'), "DDD'nd day of the year,' c'rd day of the week'")`, "322nd day of the year, 3rd day of the week"},
		{`CYPHER 25 RETURN format(datetime('1986-11-18T06:04:45.123456789+01:00[Europe/Berlin]'), "LLL d,' minute 'm', second 's', millisecond of the day 'A")`, "Nov 18, minute 4, second 45, millisecond of the day 21885123"},
		{`CYPHER 25 RETURN format(datetime('1986-11-18T06:04:45.123456789+01:00[Europe/Berlin]'), 'A')`, "21885123"},
		{`CYPHER 25 RETURN format(datetime('1986-11-18T06:04:45.123456789+01:00[Europe/Berlin]'), 'N')`, "21885123456789"},
		{`CYPHER 25 RETURN format(datetime('1986-11-18T06:04:45.123456789+01:00[Europe/Berlin]'), 'n')`, "123456789"},
		{`CYPHER 25 RETURN format(datetime('1986-11-18T06:04:45.123456789+01:00[Europe/Berlin]'), 'pppYY')`, " 86"},
		{`CYPHER 25 RETURN format(datetime('1986-11-18T06:04:45+01:00[Europe/Berlin]'), 'VV')`, "Europe/Berlin"},
		{`CYPHER 25 RETURN format(datetime('1986-11-18T06:04:45Z'), 'VV')`, "Z"},
		{`CYPHER 25 RETURN format(datetime('1986-11-18T06:04:45+05:30'), 'VV')`, "+05:30"},
		{`CYPHER 25 RETURN format(datetime('2024-01-02T03:04:05Z'), "yyyy-MM-dd['T'HH:mm[:ss]]")`, "2024-01-02T03:04:05"},
		{`CYPHER 25 RETURN format(date('2024-01-02'), "yyyy-MM-dd['T'HH:mm]")`, "2024-01-02"},
		{`CYPHER 25 RETURN format(localtime('03:04'), 'HH:mm[XXX]')`, "03:04"},
		{`CYPHER 25 RETURN format(time('03:04Z'), 'HH:mm[XXX]')`, "03:04Z"},
		{`CYPHER 25 RETURN format(date('2024-01-02'), "yyyy'['MM']'")`, "2024[01]"},
		{`CYPHER 25 RETURN format(date('2024-01-02'), "yyyy''MM")`, "2024'01"},
		{`CYPHER 25 RETURN format(date('2024-01-02'), "yyyy['it''s 'MM]")`, "2024it's 01"},
		{`CYPHER 25 RETURN format(date('2024-01-02'), 'ppppM')`, "   1"},
		{`CYPHER 25 RETURN format(datetime('1986-11-18T06:04:45.123456789+01:00[Europe/Berlin]'), 'K:mm O')`, "6:04 GMT+1"},
		{`CYPHER 25 RETURN format(duration({years: 1, months: 4, weeks: 3, days: 4, hours: 5, minutes: 6, seconds: 7, milliseconds: 8, microseconds: 9, nanoseconds: 10}), "y 'years' q 'quarters' M 'months' w 'weeks' d 'days' h 'hours' m 'minutes' s 'seconds' N 'nanos'")`, "1 years 1 quarters 1 months 3 weeks 4 days 5 hours 6 minutes 7 seconds 8009010 nanos"},
		{`CYPHER 25 RETURN format(duration({years: 1, months: 4}), "q 'quarters' M 'months'")`, "5 quarters 1 months"},
		{`CYPHER 25 RETURN format(duration({years: 1, months: 4}), "y 'years' M 'months'")`, "1 years 4 months"},
		{`CYPHER 25 RETURN format(duration({weeks: 3, days: 4}), "d 'days'")`, "25 days"},
		{`CYPHER 25 RETURN format(duration({days: 4, hours: 5, minutes: 6, seconds: 7}), "m 'minutes'")`, "306 minutes"},
		{`CYPHER 25 RETURN format(duration({months: 1}), 'pppM')`, "  1"},
		{`CYPHER 25 RETURN format(duration({nanoseconds: 123456789}), 'n|nn|nnn|nnnnnnnnn|N')`, "1|12|123|123456789|123456789"},
		{`CYPHER 25 RETURN format(duration({nanoseconds: -123456789}), 'n|nn|nnn|nnnnnnnnn|N')`, "8|87|876|876543211|-123456789"},
		{`CYPHER 25 RETURN format(duration({seconds: -1}), 's')`, "-1"},
		{`CYPHER 25 RETURN format(duration({seconds: -1}), 'ss')`, "-1"},
		{`CYPHER 25 RETURN format(duration({nanoseconds: -8}), 'NNN')`, "0-8"},
		{`CYPHER 25 RETURN format(duration({years: 1, months: 4}), "y['-'[M]]")`, "1[-[4]]"},
		{`CYPHER 25 RETURN format(date('1986-11-18'), '')`, ""},
		{`CYPHER 25 RETURN format(null), format(date('1986-11-18'), null)`, nil},
	}
	for _, c := range cases {
		result := run(t, g, c.q)
		for index, got := range result.Rows[0] {
			if got != c.want {
				t.Errorf("%s column %d: got %#v want %#v", c.q, index, got, c.want)
			}
		}
	}
	for _, query := range []string{
		`CYPHER 25 RETURN format('text')`,
		`CYPHER 25 RETURN format(date('1986-11-18'), 3)`,
		`CYPHER 25 RETURN format(date('1986-11-18'), 'HH:mm')`,
		`CYPHER 25 RETURN format(date('1986-11-18'), "'unterminated")`,
		`CYPHER 25 RETURN format(date('2024-01-02'), 'EEEEEE')`,
		`CYPHER 25 RETURN format(date('2024-01-02'), 'eeeeee')`,
		`CYPHER 25 RETURN format(date('2024-01-02'), 'cc')`,
		`CYPHER 25 RETURN format(date('2024-01-02'), 'ppEEEE')`,
		`CYPHER 25 RETURN format(duration({months: 1}), 'pMM')`,
		`CYPHER 25 RETURN format(duration({nanoseconds: 123456789}), 'nnnnnnnnnn')`,
		`CYPHER 25 RETURN format(datetime('1986-11-18T06:04:45Z'), 'V')`,
		`CYPHER 25 RETURN format(datetime('1986-11-18T06:04:45Z'), 'VVV')`,
		`CYPHER 25 RETURN format(datetime('1986-11-18T06:04:45Z'), 'OOO')`,
		`CYPHER 25 RETURN format(datetime('1986-11-18T06:04:45Z'), 'vv')`,
		`CYPHER 25 RETURN format(datetime('1986-11-18T06:04:45Z'), 'XXXXXX')`,
		`CYPHER 25 RETURN format(date('2024-01-02'), 'yyyy[MM')`,
		`CYPHER 25 RETURN format(date('2024-01-02'), 'yyyy]MM')`,
		`CYPHER 25 RETURN format(date('2024-01-02'), 'yyyy{MM}')`,
		`CYPHER 25 RETURN format(date('2024-01-02'), 'yyyy#MM')`,
		`CYPHER 25 RETURN format(date('2024-01-02'), 'yyyy[QQQQQQ]')`,
		`CYPHER 25 RETURN format(date('2024-01-02'), 'yyyy-MM-dd[XXXQQQQQQ]')`,
		`CYPHER 25 RETURN format(date('2024-01-02'), 'yyyy-MM-dd[XXX#]')`,
	} {
		if err := runErr(t, g, query); err == nil {
			t.Errorf("format accepted invalid input %q", query)
		}
	}
}

func TestFormatOptionalSectionEndHandlesQuotedAndNestedDelimiters(t *testing.T) {
	for _, test := range []struct {
		pattern string
		start   int
		want    int
	}{
		{`["]x"]tail`, 0, 5},
		{`[''x]tail`, 0, 4},
		{`['it''s [x]']tail`, 0, 12},
		{`[[HH[:mm]]]tail`, 0, 10},
	} {
		got, err := formatOptionalSectionEnd(test.pattern, test.start)
		if err != nil || got != test.want {
			t.Errorf("formatOptionalSectionEnd(%q, %d) = %d, %v; want %d", test.pattern, test.start, got, err, test.want)
		}
	}
	for _, pattern := range []string{`[HH`, `['unterminated]`} {
		if _, err := formatOptionalSectionEnd(pattern, 0); err == nil {
			t.Errorf("formatOptionalSectionEnd(%q) unexpectedly succeeded", pattern)
		}
	}
}

func TestFormatZoneNameForms(t *testing.T) {
	g := fixture(t)
	cases := []struct {
		query string
		want  any
	}{
		{`CYPHER 25 RETURN format(datetime('2024-01-15T12:00:00-08:00[America/Los_Angeles]'), 'z')`, "PST"},
		{`CYPHER 25 RETURN format(datetime('2024-01-15T12:00:00-08:00[America/Los_Angeles]'), 'zzzz')`, "Pacific Standard Time"},
		{`CYPHER 25 RETURN format(datetime('2024-07-15T12:00:00-07:00[America/Los_Angeles]'), 'zzzz')`, "Pacific Daylight Time"},
		{`CYPHER 25 RETURN format(datetime('2024-01-15T12:00:00-08:00[America/Los_Angeles]'), 'v')`, "PT"},
		{`CYPHER 25 RETURN format(datetime('2024-01-15T12:00:00-08:00[America/Los_Angeles]'), 'vvvv')`, "Pacific Time"},
		{`CYPHER 25 RETURN format(datetime('2024-01-15T12:00:00+01:00[Europe/Berlin]'), 'zzzz')`, "Central European Standard Time"},
		{`CYPHER 25 RETURN format(datetime('2024-02-29T15:04:05.123456789+01:00[Europe/Paris]'), 'v')`, "CET"},
		{`CYPHER 25 RETURN [format(datetime('2024-01-02T12:34:00+01:00'), 'z'), format(datetime('2024-01-02T12:34:00+01:00'), 'zzzz'), format(datetime('2024-01-02T12:34:00+01:00'), 'v'), format(datetime('2024-01-02T12:34:00+01:00'), 'vvvv')]`, []any{"+01:00", "+01:00", "+01:00", "+01:00"}},
		{`CYPHER 25 RETURN [format(datetime('2024-01-02T12:34:00Z'), 'z'), format(datetime('2024-01-02T12:34:00Z'), 'zzzz'), format(datetime('2024-01-02T12:34:00Z'), 'v'), format(datetime('2024-01-02T12:34:00Z'), 'vvvv')]`, []any{"Z", "Z", "Z", "Z"}},
		{`CYPHER 25 RETURN [format(datetime('2024-02-29T15:04:05+01:00[Europe/Paris]'), 'xxxx'), format(datetime('2024-02-29T15:04:05+01:00[Europe/Paris]'), 'xxxxx'), format(datetime('2024-02-29T15:04:05+01:00[Europe/Paris]'), 'XXXX')]`, []any{"+0100", "+01:00", "+0100"}},
		{`CYPHER 25 RETURN format(datetime('2024-01-15T12:00:00+05:30[Asia/Kolkata]'), 'zzzz')`, "India Standard Time"},
		{`CYPHER 25 RETURN format(datetime('2024-01-15T12:00:00+05:30[Asia/Kolkata]'), 'vvvv')`, "Kolkata Time"},
		{`CYPHER 25 RETURN toString(datetime('2024-01-15 12:00 India Standard Time', 'yyyy-MM-dd HH:mm zzzz'))`, "2024-01-15T12:00:00+05:30[Asia/Kolkata]"},
	}
	for _, test := range cases {
		result := run(t, g, test.query)
		if got := result.Rows[0][0]; !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s = %#v, want %#v", test.query, got, test.want)
		}
	}
}

func TestWithZoneNameExplicitOffsetSemantics(t *testing.T) {
	for _, test := range []struct {
		name           string
		value          time.Time
		zoneName       string
		explicitOffset bool
		wantZone       string
		wantUnnamed    bool
		wantErr        bool
	}{
		{name: "no named zone or explicit offset", value: time.Date(2024, time.January, 2, 12, 0, 0, 0, time.UTC), wantZone: "UTC"},
		{name: "explicit zero offset", value: time.Date(2024, time.January, 2, 12, 0, 0, 0, time.FixedZone("", 0)), explicitOffset: true, wantZone: "UTC"},
		{name: "explicit nonzero offset", value: time.Date(2024, time.January, 2, 12, 0, 0, 0, time.FixedZone("CET", 3600)), explicitOffset: true, wantUnnamed: true},
		{name: "valid named zone", value: time.Date(2024, time.January, 2, 12, 0, 0, 0, time.UTC), zoneName: "Europe/Rome", wantZone: "Europe/Rome"},
		{name: "matching explicit offset and named zone", value: time.Date(2024, time.January, 2, 12, 0, 0, 0, time.FixedZone("", 3600)), zoneName: "Europe/Rome", explicitOffset: true, wantZone: "Europe/Rome"},
		{name: "mismatched explicit offset and named zone", value: time.Date(2024, time.January, 2, 12, 0, 0, 0, time.UTC), zoneName: "Europe/Rome", explicitOffset: true, wantErr: true},
		{name: "unknown named zone", value: time.Date(2024, time.January, 2, 12, 0, 0, 0, time.UTC), zoneName: "Not/A_Zone", wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := withZoneName(test.value, test.zoneName, test.explicitOffset)
			if (err != nil) != test.wantErr {
				t.Fatalf("withZoneName() error = %v, wantErr %v", err, test.wantErr)
			}
			if err != nil {
				return
			}
			zone, _ := got.Zone()
			if test.wantUnnamed && got.Location().String() != "" {
				t.Errorf("explicit offset location = %q, want unnamed fixed zone", got.Location().String())
			}
			if test.wantZone != "" && got.Location().String() != test.wantZone {
				t.Errorf("withZoneName() location = %q (zone %q), want %q", got.Location().String(), zone, test.wantZone)
			}
		})
	}
}

func TestFormatRejectsNarrowSpecificTimezoneNameWidth(t *testing.T) {
	result, err := Exec(graph.New(), mustParse(t, `CYPHER 25 RETURN format(datetime('2024-01-15T12:00:00-08:00[America/Los_Angeles]'), 'zzzzz')`))
	if err == nil {
		t.Fatalf("format() accepted unsupported zzzzz width: %#v", result.Rows)
	}
}

func TestFormatTemporalZoneNameFallbacks(t *testing.T) {
	for _, test := range []struct {
		name  string
		value time.Time
		field byte
		width int
		want  string
	}{
		{
			name:  "unnamed fixed zone uses offset for short and narrow specific names",
			value: time.Date(2024, time.January, 2, 12, 0, 0, 0, time.FixedZone("", 90*60)),
			field: 'z', width: 1, want: "+01:30",
		},
		{
			name:  "unnamed fixed zone uses offset for full specific names",
			value: time.Date(2024, time.January, 2, 12, 0, 0, 0, time.FixedZone("", 90*60)),
			field: 'z', width: 4, want: "+01:30",
		},
		{
			name:  "unnamed fixed zone uses offset for generic names",
			value: time.Date(2024, time.January, 2, 12, 0, 0, 0, time.FixedZone("", 90*60)),
			field: 'v', width: 4, want: "+01:30",
		},
		{
			name:  "UTC uses ISO designator for all zone-name forms",
			value: time.Date(2024, time.January, 2, 12, 0, 0, 0, time.UTC),
			field: 'z', width: 4, want: "Z",
		},
		{
			name:  "unnamed fixed zone uses offset for narrow specific names",
			value: time.Date(2024, time.January, 2, 12, 0, 0, 0, time.FixedZone("", 90*60)),
			field: 'z', width: 5, want: "+01:30",
		},
		{
			name:  "invalid region name falls back to its zone name",
			value: time.Date(2024, time.January, 2, 12, 0, 0, 0, time.FixedZone("Invalid/Zone", 90*60)),
			field: 'v', width: 4, want: "Invalid/Zone",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := formatTemporalZoneName(test.value, test.field, test.width); got != test.want {
				t.Fatalf("formatTemporalZoneName() = %q, want %q", got, test.want)
			}
		})
	}
	local := time.Date(2024, time.January, 2, 12, 0, 0, 0, time.Local)
	if got := formatTemporalZoneName(local, 'v', 1); got == "" {
		t.Fatal("local-zone fallback returned an empty display name")
	}
	for _, test := range []struct {
		parts  []datetimeformat.Part
		name   string
		offset int
		want   string
	}{
		{parts: []datetimeformat.Part{{Type: datetimeformat.PartTimeZoneName, Value: "Pacific Time"}}, name: "PST", offset: -8 * 60 * 60, want: "Pacific Time"},
		{parts: []datetimeformat.Part{{Type: datetimeformat.PartLiteral, Value: "12"}}, name: "PST", offset: -8 * 60 * 60, want: "PST"},
		{parts: []datetimeformat.Part{{Type: datetimeformat.PartLiteral, Value: "12"}}, offset: -8 * 60 * 60, want: "-08:00"},
	} {
		if got := temporalZoneNameFromParts(test.parts, test.name, test.offset); got != test.want {
			t.Errorf("temporalZoneNameFromParts() = %q, want %q", got, test.want)
		}
	}
}

func TestFormatPaddedInstantFieldCoverage(t *testing.T) {
	value := time.Date(2024, time.January, 2, 6, 4, 5, 0, time.UTC)
	if got, err := formatPaddedInstantField(value, 'H', 1, 2, false, true, false); err != nil || got != " 6" {
		t.Fatalf("space-padded hour = %q, err=%v; want %q", got, err, " 6")
	}
	if got, err := formatPaddedInstantField(value, 'M', 2, 2, true, false, false); err != nil || got != "01" {
		t.Fatalf("exact-width month = %q, err=%v; want %q", got, err, "01")
	}
	if _, err := formatPaddedInstantField(value, 'y', 4, 3, true, false, false); err == nil {
		t.Fatal("pad modifier accepted a field wider than its pad width")
	}
	if _, err := formatPaddedInstantField(value, 'H', 1, 2, true, false, false); err == nil {
		t.Fatal("pad modifier accepted a field unavailable on DATE")
	}
}
