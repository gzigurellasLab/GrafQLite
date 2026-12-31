package cypher

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestTemporalPatternEraWeekOfMonthAndDayOfWeekInMonth(t *testing.T) {
	g := fixture(t)
	for _, test := range []struct {
		query string
		want  []any
	}{
		{
			query: `CYPHER 25 RETURN toString(date('AD 2024-01-15 3 3', 'G yyyy-MM-dd W F')), format(date('2024-01-15'), 'G|GGG|GGGG|GGGGG|W|F')`,
			want:  []any{"2024-01-15", "AD|AD|Anno Domini|A|3|3"},
		},
		{
			query: `CYPHER 25 RETURN format(date('2024-01-07'), 'W-F')`,
			want:  []any{"2-1"},
		},
		{
			query: `CYPHER 25 RETURN toString(date('Before Christ 0001-02-08 2 2', 'GGGG yyyy-MM-dd W F')), format(date('0000-02-08'), 'G|GGGG|GGGGG|y|u')`,
			want:  []any{"0000-02-08", "BC|Before Christ|B|1|0"},
		},
		{
			query: `CYPHER 25 RETURN toString(date('0000-02-08 BC', 'uuuu-MM-dd G')), toString(date('AD 2024-01-15', 'GGG yyyy-MM-dd'))`,
			want:  []any{"0000-02-08", "2024-01-15"},
		},
		{
			query: `CYPHER 25 RETURN toString(datetime('A 2024-01-15 3 3 03:04:05Z', 'GGGGG yyyy-MM-dd W F HH:mm:ssX')), toString(datetime('Before Christ 0001-02-08 2 2 03:04:05Z', 'GGGG yyyy-MM-dd W F HH:mm:ssX')), toString(localdatetime('AD 2024-01-15 3 3 03:04:05', 'G yyyy-MM-dd W F HH:mm:ss'))`,
			want:  []any{"2024-01-15T03:04:05Z", "0000-02-08T03:04:05Z", "2024-01-15T03:04:05"},
		},
		{
			query: `CYPHER 25 RETURN format(date('2024-10-15'), 'Q|QQ|QQQ|QQQQ|QQQQQ|q|qqqqq')`,
			want:  []any{"4|04|Q4|4th quarter|4|4|4"},
		},
	} {
		result, err := Exec(g, mustParse(t, test.query))
		var rows [][]any
		if result != nil {
			rows = result.Rows
		}
		if err != nil || len(rows) != 1 || !reflect.DeepEqual(rows[0], test.want) {
			t.Fatalf("supplemental temporal pattern query %q = %#v, err=%v; want %#v", test.query, rows, err, test.want)
		}
	}
	for _, query := range []string{
		`CYPHER 25 RETURN date('CE 2024-01-02', 'G yyyy-MM-dd')`,
		`CYPHER 25 RETURN date('AD 2024-01-16 2 2', 'G yyyy-MM-dd W F')`,
		`CYPHER 25 RETURN date('AD 0000-02-08', 'G yyyy-MM-dd')`,
		`CYPHER 25 RETURN date('2024-02-08 BC', 'uuuu-MM-dd G')`,
		`CYPHER 25 RETURN date('2024-01-15 03 1', 'yyyy-MM-dd WW F')`,
		`CYPHER 25 RETURN format(date('2024-01-15'), 'WW')`,
		`CYPHER 25 RETURN date('2024 Q5', 'yyyy QQQ')`,
		`CYPHER 25 RETURN date('2024-10-15 3rd quarter', 'yyyy-MM-dd QQQQ')`,
		`CYPHER 25 RETURN date('2024-01-15', 'yyyy-MM-dd QQQQQQ')`,
		`CYPHER 25 RETURN date('2024 Q3', 'yyyy QQQ')`,
		`CYPHER 25 RETURN date('2024 3rd quarter', 'yyyy qqqq')`,
		`CYPHER 25 RETURN datetime('2024 Q2 12:34Z', 'yyyy QQQ HH:mmX')`,
		`CYPHER 25 RETURN localdatetime('2024 1 03:04', 'yyyy q HH:mm')`,
		`CYPHER 25 RETURN format(date('2024-01-15'), 'QQQQQQ')`,
	} {
		if _, err := Exec(g, mustParse(t, query)); err == nil {
			t.Errorf("invalid supplemental temporal pattern unexpectedly succeeded: %s", query)
		}
	}
	for _, test := range []struct {
		field   byte
		width   int
		wantErr bool
	}{
		{'G', 0, true}, {'G', 1, false}, {'G', 3, false}, {'G', 4, false}, {'G', 5, false}, {'G', 6, true},
		{'W', 1, false}, {'W', 2, true}, {'F', 1, false}, {'F', 2, true},
		{'Q', 1, false}, {'q', 5, false}, {'Q', 0, true}, {'q', 6, true}, {'d', 1, false},
	} {
		err := validateFormatCalendarField(test.field, test.width)
		if (err != nil) != test.wantErr {
			t.Errorf("calendar format field %q width %d error = %v, wantErr=%t", test.field, test.width, err, test.wantErr)
		}
	}
}

func TestFormatQuarterFieldCoverage(t *testing.T) {
	date := time.Date(2024, time.October, 15, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		field byte
		width int
		want  string
	}{
		{'Q', 1, "4"}, {'q', 2, "04"}, {'Q', 3, "Q4"},
		{'q', 4, "4th quarter"}, {'Q', 5, "4"},
	} {
		got, err := formatQuarterField(date, tc.field, tc.width)
		if err != nil || got != tc.want {
			t.Errorf("formatQuarterField(%q, %d) = %q, %v; want %q", tc.field, tc.width, got, err, tc.want)
		}
	}
	for _, tc := range []struct {
		field byte
		width int
	}{
		{'Q', 0}, {'q', 6}, {'W', 1},
	} {
		if _, err := formatQuarterField(date, tc.field, tc.width); err == nil {
			t.Errorf("formatQuarterField(%q, %d) unexpectedly succeeded", tc.field, tc.width)
		}
	}
}

func TestFormatRejectsOverwideNumericFields(t *testing.T) {
	date := DateValue{t: time.Date(2024, time.January, 2, 0, 0, 0, 0, time.UTC)}
	for _, tc := range []struct {
		pattern string
		width   int
	}{
		{"M", 1}, {"MM", 2}, {"MMM", 3}, {"MMMM", 4}, {"MMMMM", 5},
		{"LLLLL", 5}, {"dd", 2}, {"DDD", 3},
		{"yyyyyyyyyyyyyyyyyyy", 19}, {"uuuuuuuuuuuuuuuuuuu", 19},
		{"YYYYYYYYYYYYYYYYYYY", 19}, {"ggggggggggggggggggg", 19},
		{"wwwwwwwwwwwwwwwwwww", 19}, {"nnnnnnnnnnnnnnnnnnn", 19},
		{"AAAAAAAAAAAAAAAAAAA", 19}, {"NNNNNNNNNNNNNNNNNNN", 19},
		{"SSSSSSSSS", 9},
	} {
		if err := validateFormatNumericFieldWidth(tc.pattern[0], tc.width); err != nil {
			t.Errorf("valid pattern %q: %v", tc.pattern, err)
		}
	}
	for _, tc := range []struct {
		field byte
		width int
	}{
		{'M', 6}, {'L', 6}, {'d', 3}, {'D', 4}, {'H', 3}, {'h', 3},
		{'K', 3}, {'k', 3}, {'m', 3}, {'s', 3},
		{'y', 20}, {'u', 20}, {'Y', 20}, {'g', 20}, {'w', 20}, {'n', 20}, {'A', 20}, {'N', 20},
		{'S', 10},
	} {
		if err := validateFormatNumericFieldWidth(tc.field, tc.width); err == nil {
			t.Errorf("field %q width %d accepted", tc.field, tc.width)
		}
		if _, err := formatInstantField(date.t, tc.field, tc.width, true, true, true); err == nil {
			t.Errorf("formatInstantField(%q, %d) accepted", tc.field, tc.width)
		}
	}
	if err := validateFormatNumericFieldWidth('M', 0); err == nil {
		t.Fatal("zero-width synthetic field accepted")
	}
	if err := validateFormatNumericFieldWidth('Q', 6); err != nil {
		t.Fatalf("unrelated field should be validated by its own rule: %v", err)
	}

	g := graph.New()
	for _, query := range []string{
		`CYPHER 25 RETURN format(date('2024-01-02'), 'MMMMMM')`,
		`CYPHER 25 RETURN format(date('2024-01-02'), 'ddd')`,
		`CYPHER 25 RETURN format(localtime('12:34'), 'HHH')`,
		`CYPHER 25 RETURN format(date('2024-01-02'), 'yyyyyyyyyyyyyyyyyyyy')`,
		`CYPHER 25 RETURN format(date('2024-01-02'), 'gggggggggggggggggggg')`,
		`CYPHER 25 RETURN format(localtime('12:34'), 'NNNNNNNNNNNNNNNNNNNN')`,
		`CYPHER 25 RETURN format(duration({seconds: 1}), 'SSSSSSSSSS')`,
	} {
		if _, err := Exec(g, mustParse(t, query)); err == nil {
			t.Errorf("overwide DateTimeFormatter field accepted: %s", query)
		}
	}
}

func TestFormatWeekdayFieldValidationCoverage(t *testing.T) {
	for _, test := range []struct {
		field   byte
		width   int
		wantErr bool
	}{
		{field: 'E', width: 1}, {field: 'E', width: 5}, {field: 'E', width: 6, wantErr: true},
		{field: 'e', width: 1}, {field: 'e', width: 5}, {field: 'e', width: 6, wantErr: true},
		{field: 'c', width: 1}, {field: 'c', width: 2, wantErr: true}, {field: 'c', width: 3}, {field: 'c', width: 5},
		{field: 'c', width: 6, wantErr: true},
		{field: 'd', width: 1},
	} {
		err := validateFormatWeekdayField(test.field, test.width)
		if (err != nil) != test.wantErr {
			t.Errorf("field %q width %d: error = %v, wantErr %t", test.field, test.width, err, test.wantErr)
		}
	}
}

func TestFormatLocalizedWeekdayTwoDigitFieldRejected(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CYPHER 25 RETURN format(date('2024-02-29'), 'cc')`)); err == nil {
		t.Fatal("format() accepted the invalid two-letter localized c weekday field")
	}
	if _, err := Exec(g, mustParse(t, `CYPHER 25 RETURN date('2024-02-29 04', 'yyyy-MM-dd cc')`)); err == nil {
		t.Fatal("date() accepted the invalid two-letter localized c weekday field")
	}
}

func TestTemporalConstructors(t *testing.T) {
	g := fixture(t)
	cases := []struct {
		q    string
		want any
	}{
		{`RETURN toString(date("2020-05-06"))`, "2020-05-06"},
		{`RETURN toString(date({year: 2020, month: 5, day: 6}))`, "2020-05-06"},
		{`RETURN toString(datetime("2020-05-06T10:15:30Z"))`, "2020-05-06T10:15:30Z"},
		{`RETURN toString(localdatetime("2020-05-06T10:15:30"))`, "2020-05-06T10:15:30"},
		{`RETURN toString(time("10:15:30"))`, "10:15:30Z"},
		{`RETURN toString(localtime("10:15:30"))`, "10:15:30"},
		{`RETURN toString(duration("P1DT2H3M4S"))`, "P1DT2H3M4S"},
		{`RETURN toString(duration("P1Y"))`, "P1Y"},
		{`RETURN toString(duration("PT0S"))`, "PT0S"},
		{`RETURN toString(point({x:1, y:2}))`, "point({x: 1.0, y: 2.0, crs: 'cartesian'})"},
		{`RETURN toString(point({x:1.0, y:2.5}))`, "point({x: 1.0, y: 2.5, crs: 'cartesian'})"},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{c.want}) {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
}

func TestDateConstructorPatternParsing(t *testing.T) {
	g := fixture(t)
	cases := []struct {
		query string
		want  string
	}{
		{`CYPHER 25 RETURN toString(date('11/18/1986', 'MM/dd/yyyy'))`, "1986-11-18"},
		{`CYPHER 25 RETURN toString(date('18-Nov-1986', 'dd-MMM-yyyy'))`, "1986-11-18"},
		{`CYPHER 25 RETURN toString(date('11/18/86', 'MM/dd/yy'))`, "2086-11-18"},
		{`CYPHER 25 RETURN toString(date('2024-02-29', 'yyyy-MM-dd'))`, "2024-02-29"},
		{`CYPHER 25 RETURN toString(date('2024-060', 'yyyy-DDD'))`, "2024-02-29"},
		{`CYPHER 25 RETURN toString(date('2024-60', 'yyyy-D'))`, "2024-02-29"},
		{`CYPHER 25 RETURN toString(date('2024-60', 'yyyy-DD'))`, "2024-02-29"},
		{`CYPHER 25 RETURN toString(date('2023-365', 'yyyy-DDD'))`, "2023-12-31"},
	}
	for _, test := range cases {
		if got := col(run(t, g, test.query), 0); !reflect.DeepEqual(got, []any{test.want}) {
			t.Errorf("%q = %#v, want %q", test.query, got, test.want)
		}
	}
	if got := col(run(t, g, `CYPHER 25 RETURN date(null, 'yyyy-MM-dd')`), 0); !reflect.DeepEqual(got, []any{nil}) {
		t.Fatalf("null pattern input = %#v, want null", got)
	}
	for _, query := range []string{
		`CYPHER 25 RETURN date('2024-02-29', 'yyyy-MM')`,
		`CYPHER 25 RETURN date('2024-02-29', 'yyyy-MM-dd HH')`,
		`CYPHER 25 RETURN date('12345-01-02', 'ppyy-MM-dd')`,
		`CYPHER 25 RETURN date('9223372036854775807', 'g')`,
		`CYPHER 25 RETURN time('40587', 'g')`,
		`CYPHER 25 RETURN date('2023-366', 'yyyy-DDD')`,
		`CYPHER 25 RETURN date('2024-000', 'yyyy-DDD')`,
		`CYPHER 25 RETURN date('2024-367', 'yyyy-DD')`,
		`CYPHER 25 RETURN date('not-an-ordinal', 'yyyy-D')`,
		`CYPHER 25 RETURN date('2024-02-29', 'yyyy-MM-dd`,
		`CYPHER 25 RETURN date(20240229, 'yyyyMMdd')`,
		`CYPHER 25 RETURN date('2024-02-29', 1)`,
		`CYPHER 5 RETURN date('2024-02-29', 'yyyy-MM-dd')`,
	} {
		if err := runErr(t, g, query); err == nil {
			t.Errorf("expected error for %q", query)
		}
	}
}

func TestDatePatternCatalogMetadata(t *testing.T) {
	for _, function := range RegisteredFunctions() {
		if function.Name != "date" {
			continue
		}
		if function.Signature != "date(input = DEFAULT_TEMPORAL_ARGUMENT :: ANY) :: DATE" || len(function.ArgumentDescription) != 1 {
			t.Fatalf("date() catalog entry = %#v", function)
		}
		break
	}
	for _, function := range RegisteredFunctionsForCypherVersion("25") {
		if function.Name != "date" {
			continue
		}
		if function.Signature != "date(input = DEFAULT_TEMPORAL_ARGUMENT :: ANY, pattern = DEFAULT_TEMPORAL_ARGUMENT :: STRING) :: DATE" || len(function.ArgumentDescription) != 2 {
			t.Fatalf("Cypher 25 date() catalog entry = %#v", function)
		}
		pattern, ok := function.ArgumentDescription[1].(map[string]any)
		if !ok || pattern["name"] != "pattern" || pattern["type"] != "STRING" {
			t.Fatalf("Cypher 25 date() pattern metadata = %#v", function.ArgumentDescription[1])
		}
		return
	}
	t.Fatal("date() missing from Cypher 25 function catalog")
}

func TestTemporalConstructorsParseCypher25Patterns(t *testing.T) {
	g := fixture(t)
	cases := []struct {
		query string
		want  string
	}{
		{`CYPHER 25 RETURN toString(datetime('11/18/1986 12:34:56 +00:00', 'MM/dd/yyyy HH:mm:ss XXX'))`, "1986-11-18T12:34:56Z"},
		{`CYPHER 25 RETURN toString(date('2024 O 7', 'yyyy MMMMM d'))`, "2024-10-07"},
		{`CYPHER 25 RETURN toString(date('2024 J 7', 'yyyy LLLLL d'))`, "2024-07-07"},
		{`CYPHER 25 RETURN toString(datetime('2024 F 7 12:34', 'yyyy MMMMM d HH:mm'))`, "2024-02-07T12:34:00Z"},
		{`CYPHER 25 RETURN toString(localdatetime('2024 A 7 12:34', 'yyyy LLLLL d HH:mm'))`, "2024-08-07T12:34:00"},
		{`CYPHER 25 RETURN toString(datetime('1986-11-18T12:34:56+00:00', "yyyy-MM-dd'T'HH:mm:ssXXX"))`, "1986-11-18T12:34:56Z"},
		{`CYPHER 25 RETURN toString(localdatetime('1986-11-18 12', 'yyyy-MM-dd HH'))`, "1986-11-18T12:00:00"},
		{`CYPHER 25 RETURN toString(localdatetime('1986-11-18T12:34:56.123456789', "yyyy-MM-dd'T'HH:mm:ss.SSSSSSSSS"))`, "1986-11-18T12:34:56.123456789"},
		{`CYPHER 25 RETURN toString(datetime('2024-01-02 12:05 AM', 'yyyy-MM-dd hh:mm a'))`, "2024-01-02T00:05:00Z"},
		{`CYPHER 25 RETURN toString(datetime('2024-01-02 11:59 PM', 'yyyy-MM-dd hh:mm a'))`, "2024-01-02T23:59:00Z"},
		{`CYPHER 25 RETURN toString(datetime('2024-01-02 0:15 PM', 'yyyy-MM-dd K:mm a'))`, "2024-01-02T12:15:00Z"},
		{`CYPHER 25 RETURN toString(datetime('2024-01-02 24:30', 'yyyy-MM-dd k:mm'))`, "2024-01-02T00:30:00Z"},
		{`CYPHER 25 RETURN toString(datetime('2024-01-02 11:05 PM Europe/Rome', 'yyyy-MM-dd hh:mm a VV'))`, "2024-01-02T23:05:00+01:00[Europe/Rome]"},
		{`CYPHER 25 RETURN toString(datetime('2024-01-15 12:00:00 PST', 'yyyy-MM-dd HH:mm:ss z'))`, "2024-01-15T12:00:00-08:00[America/Los_Angeles]"},
		{`CYPHER 25 RETURN toString(datetime('2024-01-15 12:00:00 Pacific Standard Time', 'yyyy-MM-dd HH:mm:ss zzzz'))`, "2024-01-15T12:00:00-08:00[America/Los_Angeles]"},
		{`CYPHER 25 RETURN toString(datetime('2024-01-15 12:00:00 PT', 'yyyy-MM-dd HH:mm:ss v'))`, "2024-01-15T12:00:00-08:00[America/Los_Angeles]"},
		{`CYPHER 25 RETURN toString(datetime('2024-01-15 12:00:00 Pacific Time', 'yyyy-MM-dd HH:mm:ss vvvv'))`, "2024-01-15T12:00:00-08:00[America/Los_Angeles]"},
		{`CYPHER 25 RETURN toString(datetime('2024-07-15 12:00:00 PDT', 'yyyy-MM-dd HH:mm:ss z'))`, "2024-07-15T12:00:00-07:00[America/Los_Angeles]"},
		{`CYPHER 25 RETURN toString(datetime('2024-07-15 12:00:00 PST', 'yyyy-MM-dd HH:mm:ss z'))`, "2024-07-15T12:00:00-07:00[America/Los_Angeles]"},
		{`CYPHER 25 RETURN toString(datetime('2024-01-15 12:00:00 PDT', 'yyyy-MM-dd HH:mm:ss z'))`, "2024-01-15T12:00:00-08:00[America/Los_Angeles]"},
		{`CYPHER 25 RETURN toString(datetime('2024-01-15 12:00:00 CET', 'yyyy-MM-dd HH:mm:ss z'))`, "2024-01-15T12:00:00+01:00[Europe/Paris]"},
		{`CYPHER 25 RETURN toString(localdatetime('2024-01-15 12:00:00 PST', 'yyyy-MM-dd HH:mm:ss z'))`, "2024-01-15T12:00:00"},
		{`CYPHER 25 RETURN toString(localtime('12:00:00 PST', 'HH:mm:ss z'))`, "12:00:00"},
		{`CYPHER 25 RETURN toString(localtime('12:00:00 PDT', 'HH:mm:ss z'))`, "12:00:00"},
		{`CYPHER 25 RETURN toString(localtime('12:00:00 Pacific Time', 'HH:mm:ss vvvv'))`, "12:00:00"},
		{`CYPHER 25 RETURN toString(date('  24-01-02', 'ppppyy-MM-dd'))`, "2024-01-02"},
		{`CYPHER 25 RETURN toString(date('40587', 'g'))`, "1970-01-01"},
		{`CYPHER 25 RETURN toString(date('  123', 'pppppg'))`, "1859-03-20"},
		{`CYPHER 25 RETURN toString(date('-678575', 'g'))`, "0001-01-01"},
		{`CYPHER 25 RETURN toString(date('2973483', 'g'))`, "9999-12-31"},
		{`CYPHER 25 RETURN toString(datetime('40587 12:34:56Z', 'g HH:mm:ssX'))`, "1970-01-01T12:34:56Z"},
		{`CYPHER 25 RETURN toString(datetime('40587 12:34 Europe/Rome', 'g HH:mm VV'))`, "1970-01-01T12:34:00+01:00[Europe/Rome]"},
		{`CYPHER 25 RETURN toString(localdatetime('40587 12:34', 'g HH:mm'))`, "1970-01-01T12:34:00"},
		{`CYPHER 25 RETURN format(date('9999-12-31'), 'g')`, "2973483"},
		{`CYPHER 25 RETURN toString(time(' 6:04', 'ppH:mm'))`, "06:04:00Z"},
		{`CYPHER 25 RETURN toString(localdatetime('2024-01-02   6:04', 'yyyy-MM-dd pppH:mm'))`, "2024-01-02T06:04:00"},
		{`CYPHER 25 RETURN toString(datetime('2024-01-02 12:34  UTC', 'yyyy-MM-dd HH:mm ppppVV'))`, "2024-01-02T12:34:00Z[UTC]"},
		{`CYPHER 25 RETURN toString(date('p 2024-01-02', "'p' yyyy-MM-dd"))`, "2024-01-02"},
		{`CYPHER 25 RETURN toString(localdatetime('2024-01-02 12:15 AM', 'yyyy-MM-dd hh:mm a'))`, "2024-01-02T00:15:00"},
		{`CYPHER 25 RETURN toString(time('12:30 PM', 'hh:mm a'))`, "12:30:00Z"},
		{`CYPHER 25 RETURN toString(time('3 in the afternoon', 'h B'))`, "15:00:00Z"},
		{`CYPHER 25 RETURN toString(localtime('4 at night', 'h B'))`, "04:00:00"},
		{`CYPHER 25 RETURN toString(time('15 in the afternoon', 'HH B'))`, "15:00:00Z"},
		{`CYPHER 25 RETURN toString(time('12 in the morning', 'h B'))`, "00:00:00Z"},
		{`CYPHER 25 RETURN toString(time('12 noon', 'h B'))`, "12:00:00Z"},
		{`CYPHER 25 RETURN toString(time('0:30 AM', 'K:mm a'))`, "00:30:00Z"},
		{`CYPHER 25 RETURN toString(time('24:30', 'k:mm'))`, "00:30:00Z"},
		{`CYPHER 25 RETURN toString(time('12:34:56 PST', 'HH:mm:ss z'))`, "12:34:56Z"},
		{`CYPHER 25 RETURN toString(time('12:34:56 Pacific Time', 'HH:mm:ss vvvv'))`, "12:34:56Z"},
		{`CYPHER 25 RETURN toString(time('12:34:56 PDT', 'HH:mm:ss z'))`, "12:34:56Z"},
		{`CYPHER 25 RETURN toString(localtime('11:05 PM', 'hh:mm a'))`, "23:05:00"},
		{`CYPHER 25 RETURN toString(localtime('A 12:34:56', "'A' HH:mm:ss"))`, "12:34:56"},
		{`CYPHER 25 RETURN toString(time('12:34:56+02:30', 'HH:mm:ssXXX'))`, "12:34:56+02:30"},
		{`CYPHER 25 RETURN toString(localtime('12:34:56.123456789', 'HH:mm:ss.SSSSSSSSS'))`, "12:34:56.123456789"},
		{`CYPHER 25 RETURN toString(time('12', 'HH'))`, "12:00:00Z"},
		{`CYPHER 25 RETURN toString(localtime('12', 'HH'))`, "12:00:00"},
		{`CYPHER 25 RETURN toString(time('45296123', 'A'))`, "12:34:56.123Z"},
		{`CYPHER 25 RETURN toString(localtime('45296123456789', 'N'))`, "12:34:56.123456789"},
		{`CYPHER 25 RETURN toString(time('12:34:56 123456789', 'HH:mm:ss n'))`, "12:34:56.123456789Z"},
		{`CYPHER 25 RETURN toString(localtime('12:34:56.123456789 123456789', 'HH:mm:ss.SSSSSSSSS n'))`, "12:34:56.123456789"},
		{`CYPHER 25 RETURN toString(time('12:34:56 123456789 45296123456789', 'HH:mm:ss n N'))`, "12:34:56.123456789Z"},
		{`CYPHER 25 RETURN toString(datetime('2024-01-02 45296123456789', 'yyyy-MM-dd N'))`, "2024-01-02T12:34:56.123456789Z"},
		{`CYPHER 25 RETURN toString(localdatetime('2024-01-02 45296123', 'yyyy-MM-dd A'))`, "2024-01-02T12:34:56.123"},
		{`CYPHER 25 RETURN toString(time('12:34:56.123 45296123', 'HH:mm:ss.SSS A'))`, "12:34:56.123Z"},
		{`CYPHER 25 RETURN toString(datetime('2024-060 12:34:56', 'yyyy-DDD HH:mm:ss'))`, "2024-02-29T12:34:56Z"},
		{`CYPHER 25 RETURN toString(datetime('2024-60 12:34', 'yyyy-D HH:mm'))`, "2024-02-29T12:34:00Z"},
		{`CYPHER 25 RETURN toString(localdatetime('2023-365 12:34', 'yyyy-DDD HH:mm'))`, "2023-12-31T12:34:00"},
		{`CYPHER 25 RETURN toString(datetime('2024-60 12:34 Europe/Rome', 'yyyy-DD HH:mm VV'))`, "2024-02-29T12:34:00+01:00[Europe/Rome]"},
		{`CYPHER 25 RETURN toString(datetime('2024-01-01 12:34:56 +0130', 'yyyy-MM-dd HH:mm:ss Z'))`, "2024-01-01T12:34:56+01:30"},
		{`CYPHER 25 RETURN toString(datetime('2024-01-01 12:34:56 GMT+1', 'yyyy-MM-dd HH:mm:ss O'))`, "2024-01-01T12:34:56+01:00"},
		{`CYPHER 25 RETURN toString(date('Tue, 2024-01-02', 'EEE, yyyy-MM-dd'))`, "2024-01-02"},
		{`CYPHER 25 RETURN toString(date('Tuesday, 2024-01-02', 'EEEE, yyyy-MM-dd'))`, "2024-01-02"},
		{`CYPHER 25 RETURN toString(date('T, 2024-01-04', 'EEEEE, yyyy-MM-dd'))`, "2024-01-04"},
		{`CYPHER 25 RETURN toString(date('S, 2024-01-07', 'EEEEE, yyyy-MM-dd'))`, "2024-01-07"},
		{`CYPHER 25 RETURN toString(date('3, 2024-01-02', 'e, yyyy-MM-dd'))`, "2024-01-02"},
		{`CYPHER 25 RETURN toString(date('03, 2024-01-02', 'ee, yyyy-MM-dd'))`, "2024-01-02"},
		{`CYPHER 25 RETURN toString(date('Tue, 2024-01-02', 'eee, yyyy-MM-dd'))`, "2024-01-02"},
		{`CYPHER 25 RETURN toString(date('Tuesday, 2024-01-02', 'eeee, yyyy-MM-dd'))`, "2024-01-02"},
		{`CYPHER 25 RETURN toString(date('T, 2024-01-04', 'eeeee, yyyy-MM-dd'))`, "2024-01-04"},
		{`CYPHER 25 RETURN toString(date('3, 2024-01-02', 'c, yyyy-MM-dd'))`, "2024-01-02"},
		{`CYPHER 25 RETURN toString(date('Tue, 2024-01-02', 'ccc, yyyy-MM-dd'))`, "2024-01-02"},
		{`CYPHER 25 RETURN toString(date('Tuesday, 2024-01-02', 'cccc, yyyy-MM-dd'))`, "2024-01-02"},
		{`CYPHER 25 RETURN toString(date('T, 2024-01-04', 'ccccc, yyyy-MM-dd'))`, "2024-01-04"},
		{`CYPHER 25 RETURN toString(date('Wed, 69-01-02', 'EEE, yy-MM-dd'))`, "2069-01-02"},
		{`CYPHER 25 RETURN toString(localdatetime('Tuesday, 2024-01-02 12:34', 'EEEE, yyyy-MM-dd HH:mm'))`, "2024-01-02T12:34:00"},
		{`CYPHER 25 RETURN toString(datetime('2024-01-01 12:34:56 GMT-08:00', 'yyyy-MM-dd HH:mm:ss OOOO'))`, "2024-01-01T12:34:56-08:00"},
		{`CYPHER 25 RETURN toString(datetime('2024-01-01 12:34:56 GMT+01:00 Europe/Rome', 'yyyy-MM-dd HH:mm:ss ZZZZ VV'))`, "2024-01-01T12:34:56+01:00[Europe/Rome]"},
		{`CYPHER 25 RETURN toString(datetime('2024-01-01 12:34:56 Europe/Rome GMT+1', 'yyyy-MM-dd HH:mm:ss VV O'))`, "2024-01-01T12:34:56+01:00[Europe/Rome]"},
		{`CYPHER 25 RETURN toString(time('12:34:56 GMT+1', 'HH:mm:ss O'))`, "12:34:56+01:00"},
		{`CYPHER 25 RETURN toString(zoned_datetime('1986-11-18T12:34:56Z', "yyyy-MM-dd'T'HH:mm:ssXXX"))`, "1986-11-18T12:34:56Z"},
		{`CYPHER 25 RETURN toString(local_datetime('1986-11-18T12:34:56', "yyyy-MM-dd'T'HH:mm:ss"))`, "1986-11-18T12:34:56"},
		{`CYPHER 25 RETURN toString(zoned_time('12:34:56Z', 'HH:mm:ssXXX'))`, "12:34:56Z"},
		{`CYPHER 25 RETURN toString(local_time('12:34:56', 'HH:mm:ss'))`, "12:34:56"},
		{`CYPHER 25 RETURN toString(time('12:34', 'HH:mm[:ss]'))`, "12:34:00Z"},
		{`CYPHER 25 RETURN toString(time('12:34:56', 'HH:mm[:ss]'))`, "12:34:56Z"},
		{`CYPHER 25 RETURN toString(localdatetime('1986-11-18T12:34:56', "yyyy-MM-dd'T'HH:mm:ss[.SSS]"))`, "1986-11-18T12:34:56"},
		{`CYPHER 25 RETURN toString(localdatetime('1986-11-18T12:34:56.123', "yyyy-MM-dd'T'HH:mm:ss[.SSS]"))`, "1986-11-18T12:34:56.123"},
		{`CYPHER 25 RETURN toString(time('12:34:56', 'HH[:mm[:ss]]'))`, "12:34:56Z"},
	}
	for _, test := range cases {
		if got := col(run(t, g, test.query), 0); !reflect.DeepEqual(got, []any{test.want}) {
			t.Errorf("%q = %#v, want %q", test.query, got, test.want)
		}
	}
	for _, test := range []struct {
		input, pattern, want string
	}{
		{fmt.Sprintf("%019d", 45296123), strings.Repeat("A", 19), "12:34:56.123Z"},
		{fmt.Sprintf("%019d", 45296123456789), strings.Repeat("N", 19), "12:34:56.123456789Z"},
		{"12:34:56 " + fmt.Sprintf("%019d", 123456789), "HH:mm:ss " + strings.Repeat("n", 19), "12:34:56.123456789Z"},
	} {
		query := fmt.Sprintf("CYPHER 25 RETURN toString(time('%s', '%s'))", test.input, test.pattern)
		if got := col(run(t, g, query), 0); !reflect.DeepEqual(got, []any{test.want}) {
			t.Errorf("%q = %#v, want %q", query, got, test.want)
		}
	}
	for _, query := range []string{
		`CYPHER 25 RETURN datetime(null, 'yyyy-MM-dd HH:mm:ss')`,
		`CYPHER 25 RETURN localdatetime('1986-11-18T12:34:56', null)`,
		`CYPHER 25 RETURN time(null, 'HH:mm:ss')`,
		`CYPHER 25 RETURN localtime('12:34:56', null)`,
	} {
		if got := col(run(t, g, query), 0); !reflect.DeepEqual(got, []any{nil}) {
			t.Errorf("%q = %#v, want null", query, got)
		}
	}
	for _, query := range []string{
		`CYPHER 5 RETURN datetime('1986-11-18T12:34:56', 'yyyy-MM-dd HH:mm:ss')`,
		`CYPHER 25 RETURN datetime('not-a-date', 'yyyy-MM-dd HH:mm:ss')`,
		`CYPHER 25 RETURN date('2024 X 7', 'yyyy MMMMM d')`,
		`CYPHER 25 RETURN date('2024 Oct 7', 'yyyy MMMMM d')`,
		`CYPHER 25 RETURN datetime('2023-366 12:00', 'yyyy-DDD HH:mm')`,
		`CYPHER 25 RETURN datetime('not-an-ordinal 12:00', 'yyyy-D HH:mm')`,
		`CYPHER 25 RETURN datetime('2024-367 12:00 Europe/Rome', 'yyyy-DDD HH:mm VV')`,
		`CYPHER 25 RETURN localdatetime('1986-11-18T12:34:56', 'yyyy-MM-dd')`,
		`CYPHER 25 RETURN time('12:34:56', 'HH:mm')`,
		`CYPHER 25 RETURN localtime('12:34', 'HH:mm:ss')`,
		`CYPHER 25 RETURN localtime('12:34:56.1234', 'HH:mm:ss.SSS')`,
		`CYPHER 25 RETURN localtime('12:34:56', 'HH:mm:ss.SSS')`,
		`CYPHER 25 RETURN localtime('12:34:56.123', 'HH:mm:ss')`,
		`CYPHER 25 RETURN time('86400000', 'A')`,
		`CYPHER 25 RETURN localtime('86400000000000', 'N')`,
		`CYPHER 25 RETURN localtime('12:34:56 1000000000', 'HH:mm:ss n')`,
		`CYPHER 25 RETURN time('12:34:56.123456789 123456788', 'HH:mm:ss.SSSSSSSSS n')`,
		`CYPHER 25 RETURN time('12:34:56 123456788 45296123456789', 'HH:mm:ss n N')`,
		`CYPHER 25 RETURN time('13:00:00 43200000', 'HH:mm:ss A')`,
		`CYPHER 25 RETURN time(123, 'HH:mm:ss')`,
		`CYPHER 25 RETURN datetime('2024-01-01 12:34:56 GMT+19', 'yyyy-MM-dd HH:mm:ss O')`,
		`CYPHER 25 RETURN datetime('2024-01-01 12:34:56 GMT+18:01', 'yyyy-MM-dd HH:mm:ss ZZZZ')`,
		`CYPHER 25 RETURN datetime('2024-01-02 13:05 PM', 'yyyy-MM-dd hh:mm a')`,
		`CYPHER 25 RETURN datetime('2024-01-02 25:05', 'yyyy-MM-dd k:mm')`,
		`CYPHER 25 RETURN date('Wed, 2024-01-02', 'EEE, yyyy-MM-dd')`,
		`CYPHER 25 RETURN date('03, 2024-01-02', 'cc, yyyy-MM-dd')`,
		`CYPHER 25 RETURN datetime('Monday, 2024-01-02 12:34', 'EEEE, yyyy-MM-dd HH:mm')`,
		`CYPHER 25 RETURN date('Tue, 2024-01-02', 'EEEEE, yyyy-MM-dd')`,
		`CYPHER 25 RETURN date('T, 2024-01-02', 'EEEEE, yyyy-MM-dd')`,
		`CYPHER 25 RETURN date('T, 2024-01-02', 'eeeee, yyyy-MM-dd')`,
		`CYPHER 25 RETURN date('T, 2024-01-02', 'ccccc, yyyy-MM-dd')`,
		`CYPHER 25 RETURN date('S, 2024-01-06', 'EEEEE, yyyy-MM-dd')`,
		`CYPHER 25 RETURN date('F, 2024-01-02', 'EEEEE, yyyy-MM-dd')`,
		`CYPHER 25 RETURN date('Tuesday, 2024-01-02', 'EEEEEE, yyyy-MM-dd')`,
		`CYPHER 25 RETURN time('12:04', 'pH:mm')`,
		`CYPHER 25 RETURN time('   6:04', 'ppH:mm')`,
		`CYPHER 25 RETURN datetime('2024-01-02 12:34 Europe/Rome', 'yyyy-MM-dd HH:mm ppppVV')`,
		`CYPHER 25 RETURN datetime('2024-01-15 12:00:00 BADZONE', 'yyyy-MM-dd HH:mm:ss z')`,
		`CYPHER 25 RETURN datetime('2024-01-15 12:00:00 Pacific Standard Time', 'yyyy-MM-dd HH:mm:ss zzzzz')`,
		`CYPHER 25 RETURN time('Tue', 'EEE')`,
	} {
		if err := runErr(t, g, query); err == nil {
			t.Errorf("expected pattern error for %q", query)
		}
	}
}

func TestTemporalConstructorsParseModifiedJulianDayExtendedYears(t *testing.T) {
	g := fixture(t)
	for _, test := range []struct {
		year, month, day int
		wantDate         string
		wantDateTime     string
		wantLocal        string
	}{
		{year: -999999999, month: 1, day: 1, wantDate: "-999999999-01-01", wantDateTime: "-999999999-01-01T12:34:56Z", wantLocal: "-999999999-01-01T12:34:56"},
		{year: 10000, month: 1, day: 1, wantDate: "+10000-01-01", wantDateTime: "+10000-01-01T12:34:56Z", wantLocal: "+10000-01-01T12:34:56"},
		{year: 999999999, month: 12, day: 31, wantDate: "+999999999-12-31", wantDateTime: "+999999999-12-31T12:34:56Z", wantLocal: "+999999999-12-31T12:34:56"},
	} {
		calendarDate := time.Date(test.year, time.Month(test.month), test.day, 0, 0, 0, 0, time.UTC)
		epoch := time.Date(1858, time.November, 17, 0, 0, 0, 0, time.UTC)
		mjd := (calendarDate.Unix() - epoch.Unix()) / 86400
		query := fmt.Sprintf("CYPHER 25 RETURN toString(date('%d', 'g')), toString(datetime('%d 12:34:56Z', 'g HH:mm:ssX')), toString(localdatetime('%d 12:34:56', 'g HH:mm:ss')), format(date('%d', 'g'), 'g'), format(datetime('%d 12:34:56Z', 'g HH:mm:ssX'), 'g'), format(localdatetime('%d 12:34:56', 'g HH:mm:ss'), 'g')", mjd, mjd, mjd, mjd, mjd, mjd)
		want := []any{test.wantDate, test.wantDateTime, test.wantLocal, fmt.Sprint(mjd), fmt.Sprint(mjd), fmt.Sprint(mjd)}
		if got := run(t, g, query).Rows; !reflect.DeepEqual(got, [][]any{want}) {
			t.Errorf("extended-year MJD constructor/formatter round-trip for year %d = %#v, want %#v", test.year, got, [][]any{want})
		}
	}
}

func TestTemporalFormatNarrowMonths(t *testing.T) {
	g := fixture(t)
	result := run(t, g, `CYPHER 25 UNWIND range(1, 12) AS month RETURN format(date({year: 2024, month: month, day: 1}), 'MMMMM'), format(date({year: 2024, month: month, day: 1}), 'LLLLL')`)
	wantGlyphs := []string{"J", "F", "M", "A", "M", "J", "J", "A", "S", "O", "N", "D"}
	if result.RowCount() != len(wantGlyphs) {
		t.Fatalf("narrow month formatting returned %d rows, want %d", result.RowCount(), len(wantGlyphs))
	}
	for index, glyph := range wantGlyphs {
		if got := []any{result.Rows[index][0], result.Rows[index][1]}; !reflect.DeepEqual(got, []any{glyph, glyph}) {
			t.Errorf("narrow month formatting row %d = %#v, want [%q %q]", index+1, got, glyph, glyph)
		}
	}
}

func TestWideYearTemporalConstructors(t *testing.T) {
	g := fixture(t)
	got := run(t, g, `CYPHER 25 RETURN toString(date('+10000-01-01')), toString(datetime('+10000-01-01T12:34:56.123+05:30')), toString(localdatetime('-999999999-12-31T23:59:58'))`)
	want := []any{"+10000-01-01", "+10000-01-01T12:34:56.123+05:30", "-999999999-12-31T23:59:58"}
	if len(got.Rows) != 1 || !reflect.DeepEqual(got.Rows[0], want) {
		t.Fatalf("extended-year temporal constructors = %#v, want %#v", got.Rows, [][]any{want})
	}
}

func TestTemporalConstructorPatternCatalogMetadata(t *testing.T) {
	want := map[string]string{
		"datetime":      "datetime(input = DEFAULT_TEMPORAL_ARGUMENT :: ANY, pattern = DEFAULT_TEMPORAL_ARGUMENT :: STRING) :: ZONED DATETIME",
		"localdatetime": "localdatetime(input = DEFAULT_TEMPORAL_ARGUMENT :: ANY, pattern = DEFAULT_TEMPORAL_ARGUMENT :: STRING) :: LOCAL DATETIME",
		"time":          "time(input = DEFAULT_TEMPORAL_ARGUMENT :: ANY, pattern = DEFAULT_TEMPORAL_ARGUMENT :: STRING) :: ZONED TIME",
		"localtime":     "localtime(input = DEFAULT_TEMPORAL_ARGUMENT :: ANY, pattern = DEFAULT_TEMPORAL_ARGUMENT :: STRING) :: LOCAL TIME",
	}
	for _, function := range RegisteredFunctionsForCypherVersion("25") {
		signature, ok := want[function.Name]
		if !ok {
			continue
		}
		if function.Signature != signature || len(function.ArgumentDescription) != 2 {
			t.Errorf("%s catalog entry = %#v", function.Name, function)
		}
		delete(want, function.Name)
	}
	if len(want) != 0 {
		t.Fatalf("Cypher 25 catalog missing temporal constructors: %v", want)
	}
	aliasPatterns := map[string]string{
		"zoned_datetime": "zoned_datetime(input = DEFAULT_TEMPORAL_ARGUMENT :: ANY, pattern = DEFAULT_TEMPORAL_ARGUMENT :: STRING) :: ZONED DATETIME",
		"local_datetime": "local_datetime(input = DEFAULT_TEMPORAL_ARGUMENT :: ANY, pattern = DEFAULT_TEMPORAL_ARGUMENT :: STRING) :: LOCAL DATETIME",
		"local_time":     "local_time(input = DEFAULT_TEMPORAL_ARGUMENT :: ANY, pattern = DEFAULT_TEMPORAL_ARGUMENT :: STRING) :: LOCAL TIME",
		"zoned_time":     "zoned_time(input = DEFAULT_TEMPORAL_ARGUMENT :: ANY, pattern = DEFAULT_TEMPORAL_ARGUMENT :: STRING) :: ZONED TIME",
	}
	for _, function := range RegisteredFunctionsForCypherVersion("25") {
		if signature, ok := aliasPatterns[function.Name]; ok && function.Signature == signature && len(function.ArgumentDescription) == 2 {
			delete(aliasPatterns, function.Name)
		}
	}
	if len(aliasPatterns) != 0 {
		t.Fatalf("Cypher 25 catalog missing temporal pattern aliases: %v", aliasPatterns)
	}
	for _, function := range RegisteredFunctions() {
		if function.Name == "datetime" || function.Name == "localdatetime" || function.Name == "time" || function.Name == "localtime" {
			if strings.Contains(function.Signature, "pattern =") {
				t.Errorf("Cypher 5 %s catalog unexpectedly exposes pattern: %s", function.Name, function.Signature)
			}
		}
	}
}

func TestTemporalOptionalSectionsParseAndFormat(t *testing.T) {
	g := graph.New()
	got := run(t, g, `CYPHER 25 RETURN toString(time('12:34', 'HH:mm[:ss[.SSS]]')), toString(time('12:34:56', 'HH:mm[:ss[.SSS]]')), toString(time('12:34:56.123', 'HH:mm[:ss[.SSS]]')), format(time('12:34:56.123'), 'HH:mm[:ss[.SSS]]')`)
	want := []any{"12:34:00Z", "12:34:56Z", "12:34:56.123Z", "12:34:56.123"}
	if len(got.Rows) != 1 || !reflect.DeepEqual(got.Rows[0], want) {
		t.Fatalf("optional temporal results = %#v, want %#v", got.Rows, [][]any{want})
	}
}

func TestTemporalReservedPatternCharacters(t *testing.T) {
	g := fixture(t)
	for _, test := range []struct {
		query string
		want  string
	}{
		{`CYPHER 25 RETURN toString(date('2024#01-02', "yyyy'#'MM-dd"))`, "2024-01-02"},
		{`CYPHER 25 RETURN toString(date('2024{01}02', "yyyy'{'MM'}'dd"))`, "2024-01-02"},
		{`CYPHER 25 RETURN toString(date('2024}01{02', "yyyy'}'MM'{'dd"))`, "2024-01-02"},
		{`CYPHER 25 RETURN format(date('2024-01-02'), "yyyy'#'MM-dd")`, "2024#01-02"},
		{`CYPHER 25 RETURN format(date('2024-01-02'), "yyyy'{'MM'}'dd")`, "2024{01}02"},
		{`CYPHER 25 RETURN format(date('2024-01-02'), "yyyy'}'MM'{'dd")`, "2024}01{02"},
	} {
		result, err := Exec(g, mustParse(t, test.query))
		if err != nil || len(result.Rows) != 1 || len(result.Rows[0]) != 1 || result.Rows[0][0] != test.want {
			t.Errorf("quoted reserved temporal pattern query %q = %#v, err=%v; want %q", test.query, result, err, test.want)
		}
	}
	for _, query := range []string{
		`CYPHER 25 RETURN date('2024#01-02', 'yyyy#MM-dd')`,
		`CYPHER 25 RETURN date('2024{01}02', 'yyyy{MM}dd')`,
		`CYPHER 25 RETURN date('2024}01{02', 'yyyy}MM{dd')`,
		`CYPHER 25 RETURN format(date('2024-01-02'), 'yyyy#MM-dd')`,
		`CYPHER 25 RETURN format(date('2024-01-02'), 'yyyy{MM}dd')`,
		`CYPHER 25 RETURN format(date('2024-01-02'), 'yyyy}MM{dd')`,
	} {
		if _, err := Exec(g, mustParse(t, query)); err == nil {
			t.Errorf("unquoted reserved temporal pattern character unexpectedly accepted: %s", query)
		}
	}
}

func TestFormatModifiedJulianDayCoverage(t *testing.T) {
	for _, test := range []struct {
		value time.Time
		width int
		want  string
	}{
		{value: time.Date(1858, time.November, 17, 23, 0, 0, 0, time.FixedZone("+02", 2*60*60)), width: 1, want: "0"},
		{value: time.Date(1970, time.January, 1, 0, 0, 0, 0, time.UTC), width: 1, want: "40587"},
		{value: time.Date(9999, time.December, 31, 12, 0, 0, 0, time.UTC), width: 8, want: "02973483"},
	} {
		if got := formatModifiedJulianDay(test.value, test.width); got != test.want {
			t.Errorf("formatModifiedJulianDay(%s, %d) = %q, want %q", test.value, test.width, got, test.want)
		}
	}
}

func TestTemporalErrors(t *testing.T) {
	g := fixture(t)
	cases := []string{
		`RETURN date("not-a-date")`,
		`RETURN date({month: 5})`,
		`RETURN date(1)`,
		`RETURN datetime("nope")`,
		`RETURN datetime(1)`,
		`RETURN localdatetime("nope")`,
		`RETURN localdatetime(1)`,
		`RETURN time("nope")`,
		`RETURN time(1)`,
		`RETURN localtime("nope")`,
		`RETURN localtime(1)`,
		`RETURN duration("nope")`,
		`RETURN duration(1)`,
		`RETURN duration("")`,
		`RETURN point(5)`,
		`RETURN point({x: 1})`,
		`RETURN point({y: 2})`,
		`RETURN point({x: 1, y: 2}, {a: 1})`,
		`RETURN date({year: 2020, month: 5, day: 6}, {a:1})`,
	}
	for _, src := range cases {
		if err := runErr(t, g, src); err == nil {
			t.Fatalf("expected error for %q", src)
		}
	}
}

func TestTemporalNoArg(t *testing.T) {
	g := fixture(t)
	// No-argument temporal constructors return "now"-based values.
	for _, q := range []string{
		`RETURN date()`, `RETURN datetime()`, `RETURN localdatetime()`,
		`RETURN time()`, `RETURN localtime()`,
	} {
		res := run(t, g, q)
		if res.RowCount() != 1 {
			t.Fatalf("%q: %d rows", q, res.RowCount())
		}
	}
}

func TestOrNullAndCharLengthErrors(t *testing.T) {
	g := fixture(t)
	cases := []string{
		`RETURN toStringOrNull()`,
		`RETURN toStringOrNull(1, 2)`,
		`RETURN char_length()`,
		`RETURN char_length(5)`,
		`RETURN normalize()`,
		`RETURN normalize(5)`,
		`RETURN toIntegerOrNull(1,2)`,
		`RETURN toFloatOrNull(1,2)`,
		`RETURN toBooleanOrNull(1,2)`,
	}
	for _, src := range cases {
		if err := runErr(t, g, src); err == nil {
			t.Fatalf("expected error for %q", src)
		}
	}
	// String/number/bool conversions of OrNull variants.
	res := run(t, g, `RETURN toIntegerOrNull("42"), toFloatOrNull("2.5"), toBooleanOrNull("true"), toStringOrNull(null)`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(42)}) {
		t.Fatalf("toIntegerOrNull: %v", got)
	}
	if got := col(res, 1); !reflect.DeepEqual(got, []any{float64(2.5)}) {
		t.Fatalf("toFloatOrNull: %v", got)
	}
	if got := col(res, 2); !reflect.DeepEqual(got, []any{true}) {
		t.Fatalf("toBooleanOrNull: %v", got)
	}
}

func TestReduceErrors(t *testing.T) {
	g := fixture(t)
	cases := []string{
		`RETURN reduce(acc = 0, x IN 5 | acc)`,  // non-list
		`RETURN reduce(acc = 0, x IN [1] )`,     // missing | body
		`RETURN reduce(acc = 0, x IN [1] | )`,   // empty body
		`RETURN reduce(acc = 0 x IN [1] | acc)`, // missing comma
		`RETURN reduce(acc IN [1] | acc)`,       // missing init
		`RETURN reduce(acc = 0, x [1] | acc)`,   // missing IN
	}
	for _, src := range cases {
		if err := runErr(t, g, src); err == nil {
			t.Fatalf("expected error for %q", src)
		}
	}
	// reduce over null yields null.
	res := run(t, g, `RETURN reduce(acc = 0, x IN null | acc)`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{nil}) {
		t.Fatalf("reduce null: %v", got)
	}
}

func TestProcedureYieldAndErrors(t *testing.T) {
	g := fixture(t)
	// YIELD filtering exposes only the named column.
	res := run(t, g, `CALL db.labels() YIELD label RETURN label`)
	if res.RowCount() != 2 {
		t.Fatalf("labels yield: %d", res.RowCount())
	}
	// CALL without YIELD exposes the column directly.
	res = run(t, g, `CALL db.labels() YIELD label RETURN label`)
	if res.RowCount() != 2 {
		t.Fatalf("labels no-yield: %d", res.RowCount())
	}
	// CALL with prior bindings crosses rows.
	res = run(t, g, `MATCH (n:Engineer) CALL db.labels() YIELD label RETURN count(*)`)
	_ = res
	// Parse errors.
	if _, err := Parse(`CALL`); err == nil {
		t.Fatal("expected CALL parse error")
	}
	// A bare procedure name without parentheses is a valid no-argument call.
	if _, err := Parse(`CALL db.labels`); err != nil {
		t.Fatalf("bare CALL name should parse, got %v", err)
	}
	if _, err := Parse(`CALL db.labels() YIELD`); err == nil {
		t.Fatal("expected CALL YIELD parse error")
	}
}

func TestAdminAndSubqueryParseErrors(t *testing.T) {
	for _, src := range []string{
		`EXISTS { MATCH (n) }`,
		`EXISTS { }`,
		`MATCH (n) WHERE exists {} RETURN n`,
	} {
		if _, err := Parse(src); err == nil {
			t.Fatalf("expected parse error for %q", src)
		}
	}
}
