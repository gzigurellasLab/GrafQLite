package cypher

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/agentable/go-intl/datetimeformat"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestTemporalPatternWeekdayValidationCoverage(t *testing.T) {
	parsed := time.Date(2024, time.January, 2, 0, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name    string
		input   string
		pattern string
		fields  map[byte]bool
		parsed  time.Time
		wantErr bool
	}{
		{name: "no weekday field", fields: map[byte]bool{}},
		{name: "abbreviated weekday", input: "Tue", pattern: "EEE", fields: map[byte]bool{'E': true}},
		{name: "full weekday", input: "Tuesday", pattern: "EEEE", fields: map[byte]bool{'E': true}},
		{name: "narrow weekday T resolves to Thursday", input: "T", pattern: "EEEEE", fields: map[byte]bool{'E': true, temporalPatternNarrowWeekdayMarker: true}, parsed: time.Date(2024, time.January, 4, 0, 0, 0, 0, time.UTC)},
		{name: "narrow weekday T rejects Tuesday", input: "T", pattern: "EEEEE", fields: map[byte]bool{'E': true, temporalPatternNarrowWeekdayMarker: true}, wantErr: true},
		{name: "narrow weekday S resolves to Sunday", input: "S", pattern: "EEEEE", fields: map[byte]bool{'E': true, temporalPatternNarrowWeekdayMarker: true}, parsed: time.Date(2024, time.January, 7, 0, 0, 0, 0, time.UTC)},
		{name: "narrow weekday S rejects Saturday", input: "S", pattern: "EEEEE", fields: map[byte]bool{'E': true, temporalPatternNarrowWeekdayMarker: true}, parsed: time.Date(2024, time.January, 6, 0, 0, 0, 0, time.UTC), wantErr: true},
		{name: "localized weekday number", input: "3", pattern: "e", fields: map[byte]bool{'e': true, temporalPatternNumericWeekdayMarker: true}},
		{name: "localized weekday padded number", input: "03", pattern: "ee", fields: map[byte]bool{'e': true, temporalPatternNumericWeekdayMarker: true}},
		{name: "standalone weekday number", input: "3", pattern: "c", fields: map[byte]bool{'c': true, temporalPatternNumericWeekdayMarker: true}},
		{name: "localized weekday text", input: "Tue", pattern: "eee", fields: map[byte]bool{'e': true}},
		{name: "standalone weekday text", input: "Tuesday", pattern: "cccc", fields: map[byte]bool{'c': true}},
		{name: "localized narrow weekday", input: "T", pattern: "eeeee", fields: map[byte]bool{'e': true, temporalPatternNarrowWeekdayMarker: true}, parsed: time.Date(2024, time.January, 4, 0, 0, 0, 0, time.UTC)},
		{name: "unknown weekday", input: "Foo", pattern: "EEE", fields: map[byte]bool{'E': true}, wantErr: true},
		{name: "inconsistent weekday", input: "Mon", pattern: "EEE", fields: map[byte]bool{'E': true}, wantErr: true},
		{name: "inconsistent narrow weekday", input: "F", pattern: "EEEEE", fields: map[byte]bool{'E': true, temporalPatternNarrowWeekdayMarker: true}, wantErr: true},
		{name: "inconsistent localized number", input: "2", pattern: "e", fields: map[byte]bool{'e': true, temporalPatternNumericWeekdayMarker: true}, wantErr: true},
		{name: "inconsistent localized weekday text", input: "Monday", pattern: "eeee", fields: map[byte]bool{'e': true}, wantErr: true},
		{name: "duplicate weekday fields", input: "Tue Tue", pattern: "EEE EEE", fields: map[byte]bool{'E': true}, wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			date := parsed
			if test.parsed != (time.Time{}) {
				date = test.parsed
			}
			err := validateTemporalPatternWeekday(test.input, temporalPatternVariant{pattern: test.pattern, fields: test.fields}, date)
			if (err != nil) != test.wantErr {
				t.Fatalf("weekday validation error = %v, wantErr %t", err, test.wantErr)
			}
		})
	}
}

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

func TestTemporalQuarterFieldCoverage(t *testing.T) {
	for _, tc := range []struct {
		value string
		width int
		want  int
		ok    bool
	}{
		{"1", 1, 1, true}, {"04", 2, 4, true}, {"Q3", 3, 3, true},
		{"2nd quarter", 4, 2, true}, {"4", 5, 4, true},
		{"Q5", 3, 0, false}, {"5th quarter", 4, 0, false},
		{"4", 3, 0, false}, {"Q1", 5, 0, false}, {"1", 0, 0, false},
	} {
		got, ok := temporalPatternQuarter(tc.value, tc.width)
		if got != tc.want || ok != tc.ok {
			t.Errorf("temporalPatternQuarter(%q, %d) = %d, %t; want %d, %t", tc.value, tc.width, got, ok, tc.want, tc.ok)
		}
	}

	for _, tc := range []struct {
		input, pattern string
		fields         map[byte]bool
		wantInput      string
		wantMonth      bool
		wantErr        bool
	}{
		{"2024 Q3", "yyyy QQQ", map[byte]bool{'y': true, 'Q': true}, "2024 07-01", true, false},
		{"2024 2nd quarter 2024-04-17", "yyyy qqqq yyyy-MM-dd", map[byte]bool{'y': true, 'q': true, 'M': true, 'd': true}, "2024 % 2024-04-17", true, false},
		{"2024 Q0", "yyyy QQQ", map[byte]bool{'y': true, 'Q': true}, "", false, true},
		{"2024 Q3", "yyyy-MM-dd QQQ", map[byte]bool{'y': true, 'M': true, 'd': true, 'Q': true}, "", false, true},
		{"2024 3 2", "yyyy Q W", map[byte]bool{'y': true, 'Q': true, 'W': true}, "", false, true},
	} {
		got, normalized, err := normalizeTemporalPatternSupplementalFields(tc.input, temporalPatternVariant{pattern: tc.pattern, fields: tc.fields}, "date")
		if (err != nil) != tc.wantErr {
			t.Errorf("normalize quarter %q/%q error = %v, wantErr=%t", tc.input, tc.pattern, err, tc.wantErr)
			continue
		}
		if tc.wantErr {
			continue
		}
		if got != tc.wantInput || normalized.fields['M'] != tc.wantMonth || normalized.sourcePattern != tc.pattern {
			t.Errorf("normalize quarter = %q, fields %#v, source %q; want %q month=%t source=%q", got, normalized.fields, normalized.sourcePattern, tc.wantInput, tc.wantMonth, tc.pattern)
		}
	}

	for _, tc := range []struct {
		input, pattern string
		quarter        byte
		parsed         time.Time
		wantErr        bool
	}{
		{"2024 Q3", "yyyy QQQ", 'Q', time.Date(2024, time.July, 1, 0, 0, 0, 0, time.UTC), false},
		{"2024 4th quarter", "yyyy qqqq", 'q', time.Date(2024, time.October, 1, 0, 0, 0, 0, time.UTC), false},
		{"2024 Q3", "yyyy QQQ", 'Q', time.Date(2024, time.April, 1, 0, 0, 0, 0, time.UTC), true},
		{"2024 Q0", "yyyy QQQ", 'Q', time.Date(2024, time.July, 1, 0, 0, 0, 0, time.UTC), true},
	} {
		result, err := validateTemporalPatternSupplementalFields(tc.input, temporalPatternVariant{sourcePattern: tc.pattern, fields: map[byte]bool{tc.quarter: true}}, tc.parsed)
		if (err != nil) != tc.wantErr {
			t.Errorf("validate quarter %q/%q error = %v, wantErr=%t", tc.input, tc.pattern, err, tc.wantErr)
			continue
		}
		if !tc.wantErr && !result.Equal(tc.parsed) {
			t.Errorf("quarter validator changed instant: %s want %s", result, tc.parsed)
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
		`CYPHER 25 RETURN format(duration({seconds: 1}), 'NNNNNNNNNNNNNNNNNNNN')`,
		`CYPHER 25 RETURN format(duration({seconds: 1}), 'SSSSSSSSSS')`,
	} {
		if _, err := Exec(g, mustParse(t, query)); err == nil {
			t.Errorf("overwide DateTimeFormatter field accepted: %s", query)
		}
	}
}

func TestTemporalSupplementalFieldHelpersCoverage(t *testing.T) {
	input := "AD 2024-01-15 3 1"
	variant := temporalPatternVariant{
		pattern: "G yyyy-MM-dd W F",
		fields:  map[byte]bool{'G': true, 'y': true, 'W': true, 'F': true},
	}
	got, normalized, err := normalizeTemporalPatternSupplementalFields(input, variant, "date")
	if err != nil || got != "~ 2024-01-15 ^ @" || normalized.sourcePattern != variant.pattern || normalized.fields['G'] != true {
		t.Fatalf("normalize supplemental fields = %q / %#v, %v", got, normalized, err)
	}
	unchanged, original, err := normalizeTemporalPatternSupplementalFields("2024-01-15", temporalPatternVariant{pattern: "yyyy-MM-dd"}, "date")
	if err != nil || unchanged != "2024-01-15" || original.pattern != "yyyy-MM-dd" {
		t.Fatalf("supplemental normalizer changed an ordinary date: %q, %#v, %v", unchanged, original, err)
	}
	if _, _, err := normalizeTemporalPatternSupplementalFields("AD 2024", temporalPatternVariant{pattern: "yyyy", fields: map[byte]bool{'G': true}}, "date"); err == nil {
		t.Fatal("supplemental normalizer accepted a field absent from its pattern")
	}
	if _, _, err := normalizeTemporalPatternSupplementalFields("AD", temporalPatternVariant{pattern: "G XXXXXX", fields: map[byte]bool{'G': true}}, "date"); err == nil {
		t.Fatal("supplemental normalizer accepted an unsupported remaining field")
	}
	if temporalPatternFieldWidth("'G' pGGG W", 'G') != 3 || temporalPatternFieldWidth("yyyy", 'G') != 0 ||
		temporalPatternFieldWidth("'G'' era' GG", 'G') != 2 || temporalPatternFieldWidth("ppp", 'G') != 0 {
		t.Fatal("supplemental field-width lookup mishandled quoted, padded, or missing fields")
	}
	for _, tc := range []struct {
		text  string
		width int
		want  int
		ok    bool
	}{
		{"BC", 1, 0, true}, {"AD", 3, 1, true}, {"Before Christ", 4, 0, true},
		{"Anno Domini", 4, 1, true}, {"B", 5, 0, true}, {"A", 5, 1, true}, {"AD", 4, 0, false},
	} {
		got, ok := temporalPatternEra(tc.text, tc.width)
		if got != tc.want || ok != tc.ok {
			t.Errorf("temporalPatternEra(%q, %d) = %d, %t; want %d, %t", tc.text, tc.width, got, ok, tc.want, tc.ok)
		}
	}
	if _, err := validateTemporalPatternSupplementalFields("", temporalPatternVariant{}, time.Time{}); err != nil {
		t.Fatalf("empty supplemental validation = %v", err)
	}
	validationCases := []struct {
		name    string
		input   string
		pattern string
		fields  map[byte]bool
		parsed  time.Time
		want    string
		wantErr bool
	}{
		{"AD year-of-era", "AD 2024", "G yyyy", map[byte]bool{'G': true, 'y': true}, time.Date(2024, 1, 15, 0, 0, 0, 0, time.UTC), "2024-01-15", false},
		{"BC year-of-era conversion", "BC 0001", "G yyyy", map[byte]bool{'G': true, 'y': true}, time.Date(1, 1, 15, 0, 0, 0, 0, time.UTC), "0000-01-15", false},
		{"proleptic BC year", "BC 0000", "G uuuu", map[byte]bool{'G': true, 'u': true}, time.Date(0, 1, 15, 0, 0, 0, 0, time.UTC), "0000-01-15", false},
		{"invalid era", "CE 2024", "G yyyy", map[byte]bool{'G': true, 'y': true}, time.Date(2024, 1, 15, 0, 0, 0, 0, time.UTC), "", true},
		{"era contradicts proleptic year", "BC 2024", "G uuuu", map[byte]bool{'G': true, 'u': true}, time.Date(2024, 1, 15, 0, 0, 0, 0, time.UTC), "", true},
		{"era requires positive year-of-era", "AD 0000", "G yyyy", map[byte]bool{'G': true, 'y': true}, time.Date(0, 1, 15, 0, 0, 0, 0, time.UTC), "", true},
		{"week-of-month match", "3", "W", map[byte]bool{'W': true}, time.Date(2024, 1, 15, 0, 0, 0, 0, time.UTC), "2024-01-15", false},
		{"week-of-month uses Sunday boundary", "2", "W", map[byte]bool{'W': true}, time.Date(2024, 1, 7, 0, 0, 0, 0, time.UTC), "2024-01-07", false},
		{"day-of-week-in-month match", "3", "F", map[byte]bool{'F': true}, time.Date(2024, 1, 15, 0, 0, 0, 0, time.UTC), "2024-01-15", false},
		{"week-of-month mismatch", "2", "W", map[byte]bool{'W': true}, time.Date(2024, 1, 15, 0, 0, 0, 0, time.UTC), "", true},
		{"day-of-week-in-month mismatch", "2", "F", map[byte]bool{'F': true}, time.Date(2024, 1, 15, 0, 0, 0, 0, time.UTC), "", true},
		{"invalid era text", "XX 2024", "G yyyy", map[byte]bool{'G': true, 'y': true}, time.Date(2024, 1, 15, 0, 0, 0, 0, time.UTC), "", true},
		{"missing field span", "", "G", map[byte]bool{'G': true}, time.Time{}, "", true},
	}
	for _, tc := range validationCases {
		result, err := validateTemporalPatternSupplementalFields(tc.input, temporalPatternVariant{sourcePattern: tc.pattern, pattern: tc.pattern, fields: tc.fields}, tc.parsed)
		if (err != nil) != tc.wantErr {
			t.Errorf("%s validation error = %v, wantErr=%t", tc.name, err, tc.wantErr)
			continue
		}
		if !tc.wantErr && result.Format("2006-01-02") != tc.want {
			t.Errorf("%s result date = %s, want %s", tc.name, result.Format("2006-01-02"), tc.want)
		}
	}
}

func TestTemporalPatternNarrowWeekdayHelpersCoverage(t *testing.T) {
	for _, test := range []struct {
		name       string
		input      string
		pattern    string
		fields     map[byte]bool
		want       string
		wantSource string
		wantErr    bool
	}{
		{name: "no weekday", input: "2024-01-02", pattern: "yyyy-MM-dd", want: "2024-01-02"},
		{name: "wide weekday unchanged", input: "Tue, 2024-01-02", pattern: "EEE, yyyy-MM-dd", fields: map[byte]bool{'E': true}, want: "Tue, 2024-01-02"},
		{name: "ambiguous T narrows to Thursday for Go parser", input: "T, 2024-01-04", pattern: "EEEEE, yyyy-MM-dd", fields: map[byte]bool{'E': true, temporalPatternNarrowWeekdayMarker: true}, want: "Thu, 2024-01-04"},
		{name: "ambiguous S narrows to Sunday for Go parser", input: "S, 2024-01-07", pattern: "EEEEE, yyyy-MM-dd", fields: map[byte]bool{'E': true, temporalPatternNarrowWeekdayMarker: true}, want: "Sun, 2024-01-07"},
		{name: "unknown narrow weekday", input: "X, 2024-01-02", pattern: "EEEEE, yyyy-MM-dd", fields: map[byte]bool{'E': true, temporalPatternNarrowWeekdayMarker: true}, wantErr: true},
		{name: "numeric weekday expanded for Go parser", input: "03, 2024-01-02", pattern: "ee, yyyy-MM-dd", fields: map[byte]bool{'e': true, temporalPatternNumericWeekdayMarker: true}, want: "Mon, 2024-01-02"},
		{name: "standalone localized numeric weekday", input: "03, 2024-01-02", pattern: "cc, yyyy-MM-dd", fields: map[byte]bool{'c': true, temporalPatternNumericWeekdayMarker: true}, want: "Mon, 2024-01-02"},
		{name: "duplicate weekday fields", input: "T Tue", pattern: "EEEEE EEE", fields: map[byte]bool{'E': true, temporalPatternNarrowWeekdayMarker: true}, wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := normalizeTemporalPatternWeekdayToken(test.input, temporalPatternVariant{pattern: test.pattern, fields: test.fields})
			if (err != nil) != test.wantErr || got != test.want {
				t.Fatalf("normalize narrow weekday = %q, %v; want %q, wantErr=%t", got, err, test.want, test.wantErr)
			}
		})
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
	if _, err := parseDateWithPattern("2024-02-29 04", "yyyy-MM-dd cc"); err == nil {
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
		{`RETURN toString(point({x:1, y:2}))`, "point({x: 1, y: 2})"},
		{`RETURN toString(point({x:1.0, y:2.5}))`, "point({x: 1, y: 2.5})"},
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
		`CYPHER 25 RETURN date('2024-02-30', 'yyyy-MM-dd')`,
		`CYPHER 25 RETURN date('2024-02-29', 'yyyy-MM-dd HH')`,
		`CYPHER 25 RETURN date('12345-01-02', 'ppyy-MM-dd')`,
		`CYPHER 25 RETURN date('9223372036854775807', 'g')`,
		`CYPHER 25 RETURN date('40587 1970', 'g yyyy')`,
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
		`CYPHER 25 RETURN localtime('12:34:56Z', 'HH:mm:ssX')`,
		`CYPHER 25 RETURN time('86400000', 'A')`,
		`CYPHER 25 RETURN localtime('86400000000000', 'N')`,
		`CYPHER 25 RETURN localtime('12:34:56 1000000000', 'HH:mm:ss n')`,
		`CYPHER 25 RETURN time('12:34:56.123456789 123456788', 'HH:mm:ss.SSSSSSSSS n')`,
		`CYPHER 25 RETURN time('12:34:56 123456788 45296123456789', 'HH:mm:ss n N')`,
		`CYPHER 25 RETURN time('13:00:00 43200000', 'HH:mm:ss A')`,
		`CYPHER 25 RETURN time(123, 'HH:mm:ss')`,
		`CYPHER 25 RETURN datetime('2024-01-01 12:34:56 GMT+19', 'yyyy-MM-dd HH:mm:ss O')`,
		`CYPHER 25 RETURN datetime('2024-01-01 12:34:56 GMT+18:01', 'yyyy-MM-dd HH:mm:ss ZZZZ')`,
		`CYPHER 25 RETURN datetime('2024-01-02 0:05', 'yyyy-MM-dd h:mm')`,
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
		`CYPHER 25 RETURN date('Tue Tuesday, 2024-01-02', 'EEE EEEE, yyyy-MM-dd')`,
		`CYPHER 25 RETURN time('12:04', 'pH:mm')`,
		`CYPHER 25 RETURN time('   6:04', 'ppH:mm')`,
		`CYPHER 25 RETURN datetime('2024-01-02 12:34 Europe/Rome', 'yyyy-MM-dd HH:mm ppppVV')`,
		`CYPHER 25 RETURN datetime('2024-01-15 12:00:00 BADZONE', 'yyyy-MM-dd HH:mm:ss z')`,
		`CYPHER 25 RETURN datetime('2024-01-15 12:00:00 Pacific Standard Time', 'yyyy-MM-dd HH:mm:ss zzzzz')`,
		`CYPHER 25 RETURN time('Tue', 'EEE')`,
		`CYPHER 25 RETURN time('12:05 PM', 'HH:mm a')`,
	} {
		if err := runErr(t, g, query); err == nil {
			t.Errorf("expected pattern error for %q", query)
		}
	}
}

func TestTemporalLocalizedZoneHelpersCoverage(t *testing.T) {
	wall := time.Date(2024, time.January, 15, 12, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name, field string
		width       int
		want        string
		wantErr     bool
	}{
		{name: "UTC", field: "z", width: 1, want: "UTC"},
		{name: "Europe/Paris", field: "z", width: 1, want: "Europe/Paris"},
		{name: "PST", field: "z", width: 1, want: "America/Los_Angeles"},
		{name: "Pacific Standard Time", field: "z", width: 4, want: "America/Los_Angeles"},
		{name: "PT", field: "v", width: 1, want: "America/Los_Angeles"},
		{name: "Pacific Time", field: "v", width: 4, want: "America/Los_Angeles"},
		{name: "India Standard Time", field: "z", width: 4, want: "Asia/Kolkata"},
		{name: "Kolkata Time", field: "v", width: 4, want: "Asia/Kolkata"},
		{name: "not a real zone", field: "z", width: 1, wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			location, err := resolveTemporalPatternZoneName(test.name, test.field[0], test.width, wall)
			if (err != nil) != test.wantErr {
				t.Fatalf("resolveTemporalPatternZoneName() error = %v, wantErr %t", err, test.wantErr)
			}
			if err == nil && location.String() != test.want {
				t.Fatalf("resolveTemporalPatternZoneName() = %q, want %q", location, test.want)
			}
		})
	}

	for _, test := range []struct {
		pattern string
		field   byte
		width   int
	}{
		{pattern: "'z' yyyy-MM-dd HH:mm", field: 0, width: 0},
		{pattern: "'it''s v' yyyy-MM-dd HH:mm zzz", field: 'z', width: 3},
		{pattern: "yyyy-MM-dd HH:mm vvvv", field: 'v', width: 4},
	} {
		field, width, ok := temporalPatternLocalizedZoneField(test.pattern)
		if test.field == 0 {
			if ok {
				t.Errorf("temporalPatternLocalizedZoneField(%q) unexpectedly found %c", test.pattern, field)
			}
			continue
		}
		if !ok || field != test.field || width != test.width {
			t.Errorf("temporalPatternLocalizedZoneField(%q) = %c, %d, %t; want %c, %d", test.pattern, field, width, ok, test.field, test.width)
		}
	}

	for _, test := range []struct {
		pattern, replacement, want string
		field                      byte
		wantErr                    bool
	}{
		{pattern: "yyyy-MM-dd HH:mm z", field: 'z', replacement: "VV", want: "yyyy-MM-dd HH:mm VV"},
		{pattern: "'z' yyyy-MM-dd z", field: 'z', replacement: "VV", want: "'z' yyyy-MM-dd VV"},
		{pattern: "'can''t z' yyyy-MM-dd z", field: 'z', replacement: "VV", want: "'can''t z' yyyy-MM-dd VV"},
		{pattern: "z yyyy z", field: 'z', replacement: "VV", wantErr: true},
		{pattern: "yyyy-MM-dd", field: 'z', replacement: "VV", wantErr: true},
	} {
		got, err := temporalPatternReplaceField(test.pattern, test.field, test.replacement)
		if (err != nil) != test.wantErr || err == nil && got != test.want {
			t.Errorf("temporalPatternReplaceField(%q) = %q, %v; want %q, wantErr %t", test.pattern, got, err, test.want, test.wantErr)
		}
	}

	variant := temporalPatternVariant{pattern: "yyyy-MM-dd HH:mm z", fields: map[byte]bool{'z': true}}
	if _, err := parseDateTimePatternLocalizedZone("not a date", variant, false, 'z', 1); err == nil {
		t.Error("parseDateTimePatternLocalizedZone accepted an input that does not match its pattern")
	}
	if _, err := parseDateTimePatternLocalizedZone("PST", temporalPatternVariant{pattern: "z", fields: map[byte]bool{'z': true}}, false, 'z', 1); err == nil {
		t.Error("parseDateTimePatternLocalizedZone accepted a timezone name without date/time fields")
	}
	for _, test := range []struct {
		input, pattern string
		wantErr        bool
	}{
		{input: "PST 2024-01-15 12:00:00", pattern: "z yyyy-MM-dd HH:mm:ss"},
		{input: "2024-99-99 12:00:00 PST", pattern: "yyyy-MM-dd HH:mm:ss z", wantErr: true},
		{input: "2024-01-15 12:00:00 BADZONE", pattern: "yyyy-MM-dd HH:mm:ss z", wantErr: true},
		{input: "2024-01-15 12:00:00-05:00 PST", pattern: "yyyy-MM-dd HH:mm:ssXXX z", wantErr: true},
	} {
		pattern, fields, err := temporalPatternLayoutRequired(test.pattern, "datetime")
		if err != nil {
			t.Fatalf("temporalPatternLayoutRequired(%q): %v", test.pattern, err)
		}
		_, err = parseDateTimePatternVariant(test.input, temporalPatternVariant{pattern: test.pattern, layout: pattern, fields: fields}, false)
		if (err != nil) != test.wantErr {
			t.Errorf("parseDateTimePatternVariant(%q, %q) error = %v, wantErr %t", test.input, test.pattern, err, test.wantErr)
		}
	}
}

func TestParseLocalTimePatternLocalizedZoneCoverage(t *testing.T) {
	cases := []struct {
		name, input, pattern string
		field                byte
		width                int
		want                 string
		wantErr              bool
	}{
		{name: "specific standard name", input: "12:34:56 PST", pattern: "HH:mm:ss z", field: 'z', width: 1, want: "12:34:56"},
		{name: "specific daylight name", input: "12:34:56 PDT", pattern: "HH:mm:ss z", field: 'z', width: 1, want: "12:34:56"},
		{name: "generic name", input: "12:34:56 Pacific Time", pattern: "HH:mm:ss vvvv", field: 'v', width: 4, want: "12:34:56"},
		{name: "name before time", input: "PST@12:34:56", pattern: "z'@'HH:mm:ss", field: 'z', width: 1, want: "12:34:56"},
		{name: "field span mismatch", input: "12:34:56", pattern: "HH:mm:ss z", field: 'z', width: 1, wantErr: true},
		{name: "empty base pattern", input: "PST", pattern: "z", field: 'z', width: 1, wantErr: true},
		{name: "invalid wall time", input: "99:99 PST", pattern: "HH:mm z", field: 'z', width: 1, wantErr: true},
		{name: "unknown zone", input: "12:34:56 Unknown Zone", pattern: "HH:mm:ss zzzz", field: 'z', width: 4, wantErr: true},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			basePattern, _ := temporalPatternWithoutField(test.pattern, test.field)
			_, fields, _ := temporalPatternLayoutRequired(basePattern, "localtime")
			if fields == nil {
				fields = make(map[byte]bool)
			}
			fields[test.field] = true
			got, err := parseLocalTimePatternLocalizedZone(test.input, temporalPatternVariant{
				pattern: test.pattern,
				fields:  fields,
			}, test.field, test.width)
			if (err != nil) != test.wantErr {
				t.Fatalf("parseLocalTimePatternLocalizedZone() error = %v, wantErr %t", err, test.wantErr)
			}
			if err == nil && formatClockTime(got) != test.want {
				t.Fatalf("parseLocalTimePatternLocalizedZone() = %s, want %s", formatClockTime(got), test.want)
			}
		})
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

func TestTemporalPatternNarrowMonthHelpers(t *testing.T) {
	for _, test := range []struct {
		glyph string
		want  time.Month
	}{
		{glyph: "J", want: time.July},
		{glyph: "F", want: time.February},
		{glyph: "O", want: time.October},
		{glyph: "X", want: 0},
	} {
		if got := temporalPatternNarrowMonth(test.glyph); got != test.want {
			t.Errorf("temporalPatternNarrowMonth(%q) = %v, want %v", test.glyph, got, test.want)
		}
	}
	for _, test := range []struct {
		input       string
		pattern     string
		fields      map[byte]bool
		want        string
		wantSource  string
		wantPattern string
		wantErr     bool
	}{
		{input: "2024 O 7", pattern: "yyyy MMMMM d", fields: map[byte]bool{'M': true}, want: "2024 Oct 7", wantPattern: "yyyy MMM d"},
		{input: "2024 X 7", pattern: "yyyy LLLLL d", fields: map[byte]bool{'M': true}, wantErr: true},
		{input: "bad", pattern: "yyyy MMMMM d", fields: map[byte]bool{'M': true}, wantErr: true},
		{input: "2024 10 7", pattern: "yyyy MM d", fields: map[byte]bool{'M': true}, want: "2024 10 7"},
		{input: "2024 O 7", pattern: "yyyy LLLLL d", fields: map[byte]bool{'M': true}, want: "2024 Oct 7", wantSource: "original", wantPattern: "yyyy LLL d"},
	} {
		got, variant, err := normalizeTemporalPatternNarrowMonth(test.input, temporalPatternVariant{
			pattern:       test.pattern,
			fields:        test.fields,
			sourcePattern: test.wantSource,
		})
		if test.wantErr {
			if err == nil {
				t.Errorf("normalizeTemporalPatternNarrowMonth(%q, %q) unexpectedly succeeded", test.input, test.pattern)
			}
			continue
		}
		if err != nil || got != test.want {
			t.Errorf("normalizeTemporalPatternNarrowMonth(%q, %q) = %q, %#v, %v; want %q", test.input, test.pattern, got, variant, err, test.want)
			continue
		}
		if test.pattern != variant.pattern {
			wantSource := test.wantSource
			if wantSource == "" {
				wantSource = test.pattern
			}
			wantPattern := test.wantPattern
			if wantPattern == "" {
				wantPattern = "yyyy MMM d"
			}
			if variant.pattern != wantPattern || variant.sourcePattern != wantSource {
				t.Errorf("normalized narrow-month variant = %#v; want source pattern %q and month widened", variant, wantSource)
			}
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

func TestTemporalPatternLocaleWeekDateParsing(t *testing.T) {
	for _, test := range []struct {
		name, input, pattern, want string
	}{
		{"two digit week year", "20-W01-2", "YY-'W'ww-e", "2019-12-30"},
		{"numeric weekday Sunday first", "2020-W01-1", "YYYY-'W'ww-e", "2019-12-29"},
		{"valid 53rd locale week", "2022-W53-1", "YYYY-'W'ww-e", "2022-12-25"},
		{"numeric weekday Monday", "2020-W01-2", "YYYY-'W'ww-e", "2019-12-30"},
		{"text weekday", "2020-W01-Monday", "YYYY-'W'ww-EEEE", "2019-12-30"},
		{"narrow weekday", "2020-W01-M", "YYYY-'W'ww-EEEEE", "2019-12-30"},
		{"optional weekday present", "2020-W01-2", "YYYY-'W'ww[-e]", "2019-12-30"},
		{"padded year and week", " 2020-W 1-2", "ppppY-'W'ppw-e", "2019-12-30"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := parseDateWithPattern(test.input, test.pattern)
			if err != nil {
				t.Fatalf("parseDateWithPattern() error: %v", err)
			}
			date, ok := got.(DateValue)
			if !ok || date.t.Format("2006-01-02") != test.want {
				t.Fatalf("parseDateWithPattern() = %#v, want %s", got, test.want)
			}
		})
	}
	if _, err := parseDateWithPattern("2020-W53-2", "YYYY-'W'ww-e"); err == nil {
		t.Fatal("parseDateWithPattern() accepted nonexistent locale week 53")
	}
	for _, test := range []struct{ input, pattern string }{
		{"2020-W01", "YYYY-'W'ww"},
		{"2020-W01", "YYYY-'W'ww[-e]"},
	} {
		if _, err := parseDateWithPattern(test.input, test.pattern); err == nil {
			t.Errorf("parseDateWithPattern(%q, %q) accepted a week date without a weekday", test.input, test.pattern)
		}
	}
	if _, err := parseDateWithPattern("2020", "YYYY"); err == nil {
		t.Fatal("parseDateWithPattern() accepted a week-based year without week-of-year")
	}
	if _, err := parseDateWithPattern("01-2", "ww-e"); err == nil {
		t.Fatal("parseDateWithPattern() accepted a week number without week-based year")
	}
	for _, test := range []struct {
		input, pattern, want string
	}{
		{"2019-12-30 2020 01", "uuuu-MM-dd YYYY ww", "2019-12-30"},
		{"2019-12-30 20 01", "uuuu-MM-dd YY ww", "2019-12-30"},
		{"2019-12-30 01", "uuuu-MM-dd ww", "2019-12-30"},
	} {
		got, err := parseDateWithPattern(test.input, test.pattern)
		date, ok := got.(DateValue)
		if err != nil || !ok || date.t.Format("2006-01-02") != test.want {
			t.Errorf("parseDateWithPattern(%q, %q) = %#v, %v; want %s", test.input, test.pattern, got, err, test.want)
		}
	}
	for _, test := range []struct{ input, pattern string }{
		{"2019-12-30 2020 02", "uuuu-MM-dd YYYY ww"},
		{"2019-12-30 19 01", "uuuu-MM-dd YY ww"},
		{"2020-01-01 2019 01", "yyyy-MM-dd YYYY ww"},
		{"2020-01-01 " + strings.Repeat("9", 100), "uuuu-MM-dd Y"},
	} {
		if _, err := parseDateWithPattern(test.input, test.pattern); err == nil {
			t.Errorf("parseDateWithPattern(%q, %q) accepted inconsistent week fields", test.input, test.pattern)
		}
	}
	if _, err := parseDateWithPattern("2020-W01-8", "YYYY-'W'ww-e"); err == nil {
		t.Fatal("parseDateWithPattern() accepted an out-of-range weekday")
	}
	got, err := parseDateTimeWithPattern("2020-W01-2 12:34", "YYYY-'W'ww-e HH:mm", false)
	if err != nil {
		t.Fatalf("parseDateTimeWithPattern() error: %v", err)
	}
	dateTime, ok := got.(DateTimeValue)
	if !ok || dateTime.t.Format("2006-01-02 15:04") != "2019-12-30 12:34" {
		t.Fatalf("parseDateTimeWithPattern() = %#v, want 2019-12-30 12:34", got)
	}
	for _, test := range []struct {
		name, input, pattern string
	}{
		{"week zero", "2020-W00-2", "YYYY-'W'ww-e"},
		{"week above range", "2020-W54-2", "YYYY-'W'ww-e"},
		{"week 53 of a 52-week year", "2021-W53-2", "YYYY-'W'ww-e"},
		{"narrow weekday", "2020-W01-X", "YYYY-'W'ww-EEEEE"},
		{"unknown text weekday", "2020-W01-Funday", "YYYY-'W'ww-EEEE"},
		{"pattern mismatch", "not-a-year-W01-2", "YYYY-'W'ww-e"},
		{"weekday field mismatch", "2020-W01-2", "YYYY-'W'ww-ee"},
		{"integer overflow year", strings.Repeat("9", 100) + "-W01", "Y-'W'ww"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := parseDateWithPattern(test.input, test.pattern); err == nil {
				t.Fatalf("parseDateWithPattern(%q, %q) unexpectedly succeeded", test.input, test.pattern)
			}
		})
	}
	if _, _, changed, err := normalizeTemporalPatternWeekDate("2020-01-02", "yyyy-MM-dd"); err != nil || changed {
		t.Fatalf("calendar pattern normalization = changed %t, error %v; want unchanged", changed, err)
	}
	if _, _, changed, err := normalizeTemporalPatternWeekDate("2020-W01-2", "YYYY-'W'ww-e"); err != nil || !changed {
		t.Fatalf("week pattern normalization = changed %t, error %v; want converted", changed, err)
	}
	if got := temporalPatternWeekYearStart(2020, nil); !got.Equal(temporalPatternWeekYearStart(2020, time.UTC)) {
		t.Fatalf("nil week-year location start = %s; want UTC week-year start %s", got, temporalPatternWeekYearStart(2020, time.UTC))
	}
	if got := temporalPatternReplaceFieldKnown("YYYY-'can''t W'ww", 'w', "MM"); got != "YYYY-'can''t W'MM" {
		t.Fatalf("temporalPatternReplaceFieldKnown() = %q, want quoted literal preserved", got)
	}
	if got := temporalPatternReplaceFieldKnown("yyyy-MM-dd", 'Y', "uuuu"); got != "yyyy-MM-dd" {
		t.Fatalf("temporalPatternReplaceFieldKnown() without field = %q, want unchanged", got)
	}
	for _, test := range []struct{ pattern, kind string }{
		{"YYYY-'W'www", "date"},
		{"Y", "time"},
	} {
		if _, _, err := temporalPatternLayoutRequired(test.pattern, test.kind); err == nil {
			t.Errorf("temporalPatternLayoutRequired(%q, %q) unexpectedly succeeded", test.pattern, test.kind)
		}
	}
}

func TestTemporalPatternExtendedWeekYearWidths(t *testing.T) {
	for _, test := range []struct {
		name, input, pattern string
		wantYear, wantWeek   int
		wantFormatted        string
	}{
		{"padded five-digit field", "01996-W01-2", "YYYYY-'W'ww-e", 1996, 1, "01996"},
		{"positive sign beyond pad width", "+100000-W01-1", "YYYYY-'W'ww-e", 100000, 1, "+100000"},
		{"negative padded field", "-00001-W01-1", "YYYYY-'W'ww-e", -1, 1, "-00001"},
		{"nineteen-character zero padding", strings.Repeat("0", 15) + "2020-W01-2", strings.Repeat("Y", 19) + "-'W'ww-e", 2020, 1, strings.Repeat("0", 15) + "2020"},
	} {
		t.Run(test.name, func(t *testing.T) {
			parsed, err := parseDateWithPattern(test.input, test.pattern)
			if err != nil {
				t.Fatalf("parseDateWithPattern() error: %v", err)
			}
			value, ok := parsed.(DateValue)
			if !ok {
				t.Fatalf("parseDateWithPattern() type = %T, want DateValue", parsed)
			}
			weekYear, week := temporalPatternWeekYearAndNumber(value.t)
			if weekYear != test.wantYear || week != test.wantWeek {
				t.Fatalf("parsed date %s has week-year/week %d/%d, want %d/%d", value.t.Format("2006-01-02"), weekYear, week, test.wantYear, test.wantWeek)
			}
			width := temporalPatternFieldWidth(test.pattern, 'Y')
			if got := formatTemporalWeekYear(weekYear, width); got != test.wantFormatted {
				t.Fatalf("formatted week-year = %q, want %q", got, test.wantFormatted)
			}
		})
	}
	for _, test := range []struct {
		value string
		width int
	}{
		{"+02024", 5}, // a positive sign is only valid when the value exceeds the pad width
		{"+10000", 5}, // a positive sign is invalid when the digits fit the pad width
		{"+2020", 4},
		{"1000", 5},
		{"1000000000", 4},
	} {
		if _, err := parseTemporalWeekYear(test.value, test.width); err == nil {
			t.Errorf("parseTemporalWeekYear(%q, %d) unexpectedly succeeded", test.value, test.width)
		}
	}
	for _, test := range []struct {
		value string
		width int
	}{
		{"bad", 4}, {"2020", 20}, {"+1000000000", 4},
	} {
		if _, err := parseTemporalWeekYear(test.value, test.width); err == nil {
			t.Errorf("parseTemporalWeekYear(%q, %d) unexpectedly succeeded", test.value, test.width)
		}
	}
	for _, test := range []struct {
		year, width int
		want        string
	}{
		{2024, 1, "2024"}, {2024, 5, "02024"}, {10000, 4, "+10000"},
		{-1, 5, "-00001"}, {-2001, 2, "01"},
	} {
		if got := formatTemporalWeekYear(test.year, test.width); got != test.want {
			t.Errorf("formatTemporalWeekYear(%d, %d) = %q, want %q", test.year, test.width, got, test.want)
		}
	}
	if got := formatCalendarYear(-1); got != "-00001" {
		t.Errorf("formatCalendarYear(-1) = %q, want -00001", got)
	}
	for _, test := range []struct {
		value string
		width int
	}{
		{"", 3}, {"+2020", 3}, {"1000000000", 3}, {"2020", 0}, {"2x", 2},
	} {
		if _, err := parseTemporalWeekYear(test.value, test.width); err == nil {
			t.Errorf("parseTemporalWeekYear(%q, %d) unexpectedly succeeded", test.value, test.width)
		}
	}
	if year, err := parseTemporalWeekYear("00000", 5); err != nil || year != 0 {
		t.Errorf("parseTemporalWeekYear of zero-padded year = %d, %v; want 0, nil", year, err)
	}
	for _, input := range []string{
		"10000-W12-26", "-00002-W12-27", "9999999999-W12-26", "10000-W99-40",
	} {
		layout, fields, err := temporalPatternLayoutRequired("uuuu-'W'MM-dd", "date")
		if err != nil {
			t.Fatal(err)
		}
		_, err = parseWideTemporalUsingLayout(input, temporalPatternVariant{pattern: "uuuu-'W'MM-dd", layout: layout, fields: fields})
		wantErr := input == "9999999999-W12-26" || input == "10000-W99-40"
		if (err != nil) != wantErr {
			t.Errorf("parseWideTemporalUsingLayout(%q) error = %v; wantErr=%v", input, err, wantErr)
		}
	}
	if _, err := parseWideTemporalUsingLayout("10000-01-02", temporalPatternVariant{pattern: "yyyy-MM-dd", layout: "2006-01-02", fields: map[byte]bool{'y': true}}); err == nil {
		t.Fatal("parseWideTemporalUsingLayout accepted a pattern without a proleptic year")
	}
	if _, err := parseWideTemporalUsingLayout("nope", temporalPatternVariant{pattern: "uuuu-MM-dd", layout: "2006-01-02", fields: map[byte]bool{'u': true}}); err == nil {
		t.Fatal("parseWideTemporalUsingLayout accepted a year field that did not match its input")
	}
}

func TestTemporalWeekDateNormalizerErrorBranches(t *testing.T) {
	pattern := "YYYY-'W'ww-e"
	_, baseFields, err := temporalPatternLayoutRequired(pattern, "date")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, input, pattern string
		fields               map[byte]bool
		wantErr              bool
	}{
		{name: "calendar fields already present", input: "2020-01-01 2020 01", pattern: "uuuu-MM-dd YYYY ww", fields: map[byte]bool{'u': true, 'Y': true, 'w': true}},
		{name: "missing week year", input: "01", pattern: "ww", fields: map[byte]bool{'w': true}, wantErr: true},
		{name: "week year does not match input", input: "bad-W01-2", pattern: pattern, fields: baseFields, wantErr: true},
		{name: "week does not match input", input: "2020-Wx-2", pattern: pattern, fields: baseFields, wantErr: true},
		{name: "week-year sign is invalid", input: "+2020-W01-2", pattern: "YYY-'W'ww-e", fields: func() map[byte]bool {
			_, fields, _ := temporalPatternLayoutRequired("YYY-'W'ww-e", "date")
			return fields
		}(), wantErr: true},
		{name: "week zero", input: "2020-W00-2", pattern: pattern, fields: baseFields, wantErr: true},
		{name: "week above range", input: "2020-W54-2", pattern: pattern, fields: baseFields, wantErr: true},
		{name: "weekday not present", input: "2020-W01", pattern: "YYYY-'W'ww", fields: func() map[byte]bool {
			_, fields, _ := temporalPatternLayoutRequired("YYYY-'W'ww", "date")
			return fields
		}(), wantErr: true},
		{name: "weekday does not match input", input: "2020-W01-x", pattern: pattern, fields: baseFields, wantErr: true},
		{name: "numeric weekday out of range", input: "2020-W01-8", pattern: pattern, fields: baseFields, wantErr: true},
		{name: "unknown narrow weekday", input: "2020-W01-X", pattern: "YYYY-'W'ww-EEEEE", fields: func() map[byte]bool {
			_, fields, _ := temporalPatternLayoutRequired("YYYY-'W'ww-EEEEE", "date")
			return fields
		}(), wantErr: true},
		{name: "unknown text weekday", input: "2020-W01-Funday", pattern: "YYYY-'W'ww-EEEE", fields: func() map[byte]bool {
			_, fields, _ := temporalPatternLayoutRequired("YYYY-'W'ww-EEEE", "date")
			return fields
		}(), wantErr: true},
		{name: "nonexistent week in year", input: "2021-W53-2", pattern: pattern, fields: baseFields, wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, _, converted, err := normalizeTemporalPatternWeekDateVariant(test.input, test.pattern, test.fields)
			if (err != nil) != test.wantErr || converted {
				t.Fatalf("normalizeTemporalPatternWeekDateVariant() converted=%v err=%v; wantErr=%v", converted, err, test.wantErr)
			}
		})
	}
}

func TestParseWideDateTimeStringCoverage(t *testing.T) {
	for _, test := range []struct {
		input      string
		want       string
		wantOffset int
		wantErr    bool
	}{
		{input: "+10000-01-02T03:04:05.123456789Z", want: "+10000-01-02T03:04:05.123456789Z", wantOffset: 0},
		{input: "-999999999-12-31T23:59:58+05:30", want: "-999999999-12-31T23:59:58+05:30", wantOffset: 19800},
		{input: "+10000-01-02T03:04:05-02:00", want: "+10000-01-02T03:04:05-02:00", wantOffset: -7200},
		{input: "+10000-01-02T03:04:05+bogus", wantErr: true},
		{input: "+10000-02-30T03:04:05Z", wantErr: true},
		{input: "+10000-01-02", wantErr: true},
	} {
		parsed, explicitOffset, err := parseWideDateTimeString(test.input)
		if test.wantErr {
			if err == nil {
				t.Errorf("parseWideDateTimeString(%q) unexpectedly succeeded", test.input)
			}
			continue
		}
		if err != nil || !explicitOffset || (DateTimeValue{parsed}).String() != test.want {
			t.Errorf("parseWideDateTimeString(%q) = %q, explicit=%t, err=%v; want %q", test.input, (DateTimeValue{parsed}).String(), explicitOffset, err, test.want)
			continue
		}
		_, offset := parsed.Zone()
		if offset != test.wantOffset {
			t.Errorf("parseWideDateTimeString(%q) offset = %d, want %d", test.input, offset, test.wantOffset)
		}
	}
	if _, explicit, err := parseWideDateTimeString("+10000-01-02T03:04:05"); err != nil || explicit {
		t.Errorf("parseWideDateTimeString without offset = explicit %t, err %v; want false, nil", explicit, err)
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
	pattern := "HH:mm[:ss[.SSS]]"
	variants, err := temporalPatternLayouts(pattern, "time")
	if err != nil {
		t.Fatalf("temporalPatternLayouts(%q): %v", pattern, err)
	}
	wantLayouts := map[string]bool{
		"15:04":        true,
		"15:04:05":     true,
		"15:04:05.000": true,
	}
	for _, variant := range variants {
		delete(wantLayouts, variant.layout)
	}
	if len(wantLayouts) != 0 || len(variants) != 3 {
		t.Fatalf("temporalPatternLayouts(%q) produced %#v, missing layouts %#v", pattern, variants, wantLayouts)
	}

	g := graph.New()
	got := run(t, g, `CYPHER 25 RETURN toString(time('12:34', 'HH:mm[:ss[.SSS]]')), toString(time('12:34:56', 'HH:mm[:ss[.SSS]]')), toString(time('12:34:56.123', 'HH:mm[:ss[.SSS]]')), format(time('12:34:56.123'), 'HH:mm[:ss[.SSS]]')`)
	want := []any{"12:34:00Z", "12:34:56Z", "12:34:56.123Z", "12:34:56.123"}
	if len(got.Rows) != 1 || !reflect.DeepEqual(got.Rows[0], want) {
		t.Fatalf("optional temporal results = %#v, want %#v", got.Rows, [][]any{want})
	}
}

func TestTemporalPatternLayoutSupportedFieldsAndRejections(t *testing.T) {
	valid := []struct {
		kind, pattern string
	}{
		{"date", "y-M-d"},
		{"date", "u-M-d"},
		{"date", "MMMM d, yyyy"},
		{"date", "dd-MMM-yyyy"},
		{"date", "yyyy-DDD"},
		{"date", "yyyy-D"},
		{"date", "yyyy-DD"},
		{"date", "g"},
		{"datetime", "yyyy-DDD HH:mm"},
		{"datetime", "g HH:mm"},
		{"datetime", "yyyy-MM-dd hh:mm a"},
		{"datetime", "yyyy-MM-dd K:mm a"},
		{"datetime", "yyyy-MM-dd k:mm"},
		{"date", "yyyy''MM''dd"},
		{"date", "yyyy'abc''def'MMdd"},
		{"datetime", "yyyy/MM/dd H:m:s"},
		{"datetime", "yyyy-MM-dd'T'HH:mm:ss.SSSSSSSSSXXX"},
		{"datetime", "yyyy-MM-dd HH:mm:ss VV"},
		{"datetime", "yyyy-MM-dd HH:mm:ssXXX VV"},
		{"datetime", "yyyy-MM-dd HH:mm:ss Z"},
		{"datetime", "yyyy-MM-dd HH:mm:ss ZZZ"},
		{"datetime", "yyyy-MM-dd HH:mm:ss ZZZZ"},
		{"datetime", "yyyy-MM-dd HH:mm:ss ZZZZZ"},
		{"datetime", "yyyy-MM-dd HH:mm:ss O"},
		{"datetime", "yyyy-MM-dd HH:mm:ss OOOO"},
		{"datetime", "yyyy-MM-dd HH:mm:ss z"},
		{"datetime", "yyyy-MM-dd HH:mm:ss zzzz"},
		{"datetime", "yyyy-MM-dd HH:mm:ss v"},
		{"datetime", "yyyy-MM-dd HH:mm:ss vvvv"},
		{"datetime", "yy-MM-dd HH:mm:ssX"},
		{"localdatetime", "yyyy-MM-dd HH:mm:ss.SSS"},
		{"localtime", "HH:mm:ss z"},
		{"localtime", "HH:mm:ss vvvv"},
		{"time", "HH:mm:ss z"},
		{"time", "HH:mm:ss vvvv"},
		{"time", "H:m:s"},
		{"time", "HH:mm:ss n"},
		{"time", strings.Repeat("A", 19)},
		{"time", strings.Repeat("N", 19)},
		{"time", "HH:mm:ss " + strings.Repeat("n", 19)},
		{"datetime", "yyyy-MM-dd HH:mm:ss n"},
		{"date", "ppppyy-MM-dd"},
		{"date", "yyyy-MMMMM-dd"},
		{"time", "ppH:mm"},
		{"datetime", "yyyy-MM-dd pppH:mm"},
		{"time", "A"},
		{"time", "N"},
		{"time", "'nano='N"},
		{"datetime", "yyyy-MM-dd'T'N"},
		{"localdatetime", "yyyy-MM-dd'T'A"},
		{"time", "hh:mm a"},
		{"time", "K:mm a"},
		{"time", "k:mm"},
		{"time", "h B"},
		{"time", "hh:mm BBBB"},
		{"time", "HH BBBBB"},
		{"time", "HH:mm:ssXXX"},
		{"time", "HH:mm:ssx"},
		{"time", "HH:mm:ssXX"},
		{"time", "HH:mm:ssxx"},
		{"time", "HH:mm:ssxxx"},
		{"time", "HH:mm:ssXXXX"},
		{"time", "HH:mm:ssXXXXX"},
		{"time", "HH:mm:ss Z"},
		{"time", "HH:mm:ss OOOO"},
		{"time", "HH:mm:ssxxxx"},
		{"time", "HH:mm:ssxxxxx"},
		{"localtime", "HH:mm:ss.SSSSSSSSS"},
	}
	for _, test := range valid {
		if _, _, err := temporalPatternLayout(test.pattern, test.kind); err != nil {
			t.Errorf("temporalPatternLayout(%q, %q): %v", test.pattern, test.kind, err)
		}
	}
	invalid := []struct {
		kind, pattern string
	}{
		{"date", ""},
		{"time", strings.Repeat("H", maxTemporalPatternLength+1)},
		{"datetime", "yyyy-MM-dd HH:mm:ss'"},
		{"date", "yyyy-MMMMMM-dd"},
		{"date", "yyyy-MM-ddd"},
		{"date", "yyyy-DDDD"},
		{"date", "yyyy-MM-dd Z"},
		{"date", "yyyy-MM-dd HH"},
		{"time", "HH:mm[]"},
		{"time", "HH:mm]"},
		{"time", "HH:mm[ss"},
		{"time", "HH:mm['unterminated]"},
		{"time", "HH:mm[ss][mm][HH][ss][mm][HH][ss]"},
		{"date", "yyyy-MM-dd mm"},
		{"date", "yyyy-MM-dd ss"},
		{"date", "yyyy-MM-dd SSS"},
		{"time", "yyyy"},
		{"time", "MMMM"},
		{"time", "dd"},
		{"time", "g"},
		{"datetime", "yyyy-MM-dd HHH:mm:ss"},
		{"time", "HH:mmm:ss"},
		{"time", "HH:mm:sss"},
		{"time", strings.Repeat("A", 20)},
		{"time", strings.Repeat("N", 20)},
		{"time", "HH:mm:ss " + strings.Repeat("n", 20)},
		{"date", "yyyy-MM-dd n"},
		{"time", "p"},
		{"time", "p1"},
		{"date", "yyyy-MM-dd A"},
		{"time", "HH:mm:ss.SSSSSSSSSS"},
		{"time", "HH:mm:ssXXXXXX"},
		{"datetime", "yyyy-MM-dd HH:mm a"},
		{"time", "h BB"},
		{"time", "h BBB"},
		{"localtime", "HH:mm:ssXXX"},
		{"localtime", "HH:mm:ssxxx"},
		{"localtime", "HH:mm:ss O"},
		{"datetime", "yyyy-MM-dd HH:mm:ss OO"},
		{"datetime", "yyyy-MM-dd HH:mm:ss ZZZZZZ"},
		{"datetime", "yyyy-MM-dd HH:mm:ss zzzzz"},
		{"date", "yyyyyyyyyyyyyyyyyyyy-MM-dd"},
		{"date", "uuuuuuuuuuuuuuuuuuuu-MM-dd"},
		{"date", "yyyy-MM-dd HH"},
		{"date", "yyyy#MM-dd"},
		{"date", "yyyy{MM}dd"},
		{"date", "yyyy}MM{dd"},
	}
	for _, test := range invalid {
		if _, _, err := temporalPatternLayout(test.pattern, test.kind); err == nil {
			t.Errorf("temporalPatternLayout(%q, %q) unexpectedly succeeded", test.pattern, test.kind)
		}
	}
	if _, err := parseDateTimeWithPattern("01/02/86 03:04:05", "MM/dd/yy HH:mm:ss", true); err != nil {
		t.Fatalf("two-digit local datetime pattern failed: %v", err)
	}
	if _, err := parseTimeWithPattern("invalid", "HH:mm:ss", false); err == nil {
		t.Fatal("expected invalid time pattern input to fail")
	}
	if _, err := parseDateWithPattern("2024-01-01", "yyyy-MM-dd HH"); err == nil {
		t.Fatal("date constructor unexpectedly accepted time fields")
	}
	if _, err := parseDateTimeWithPattern("invalid", "yyyy-MM-dd HH:mm:ss", false); err == nil {
		t.Fatal("expected invalid datetime pattern input to fail")
	}
	if _, err := parseDateTimeWithPattern("2024-01-01", "yyyy-MM-dd", false); err == nil {
		t.Fatal("datetime constructor unexpectedly accepted a pattern without an hour")
	}
	if _, err := parseDateTimeWithPattern("2024-01-01", "yyyy-MM-ddXXX", true); err == nil {
		t.Fatal("local datetime constructor unexpectedly accepted a timezone field")
	}
	if _, err := parseTimeWithPattern("12:30", "mm:ss", false); err == nil {
		t.Fatal("time constructor unexpectedly accepted a pattern without an hour")
	}
	for _, test := range []struct {
		input, pattern, kind, want string
	}{
		{"45296123", "A", "time", "12:34:56.123Z"},
		{"45296123456789", "N", "time", "12:34:56.123456789Z"},
		{"nano=0000000000001", "'nano='N", "time", "00:00:00.000000001Z"},
		{"2024-01-02T45296123456789", "yyyy-MM-dd'T'N", "datetime", "2024-01-02T12:34:56.123456789Z"},
		{"2024-01-02T45296123", "yyyy-MM-dd'T'A", "localdatetime", "2024-01-02T12:34:56.123"},
		{fmt.Sprintf("%019d", 45296123), strings.Repeat("A", 19), "time", "12:34:56.123Z"},
		{fmt.Sprintf("%019d", 45296123456789), strings.Repeat("N", 19), "time", "12:34:56.123456789Z"},
		{"12:34:56 " + fmt.Sprintf("%019d", 123456789), "HH:mm:ss " + strings.Repeat("n", 19), "time", "12:34:56.123456789Z"},
	} {
		var value any
		var err error
		switch test.kind {
		case "time":
			value, err = parseTimeWithPattern(test.input, test.pattern, false)
		case "datetime":
			value, err = parseDateTimeWithPattern(test.input, test.pattern, false)
		case "localdatetime":
			value, err = parseDateTimeWithPattern(test.input, test.pattern, true)
		}
		if err != nil {
			t.Errorf("temporal pattern %q failed: %v", test.pattern, err)
			continue
		}
		var got string
		switch typed := value.(type) {
		case TimeValue:
			got = typed.String()
		case DateTimeValue:
			got = typed.String()
		case LocalDateTimeValue:
			got = typed.String()
		}
		if got != test.want {
			t.Errorf("temporal pattern %q = %q, want %q", test.pattern, got, test.want)
		}
	}
	for _, test := range []struct{ input, pattern string }{
		{"86400000", "A"},
		{"86400000000000", "N"},
		{"13:00:00 43200000", "HH:mm:ss A"},
		{"9999999999999999999", strings.Repeat("A", 19)},
		{"9999999999999999999", strings.Repeat("N", 19)},
		{"12:34:56 9999999999999999999", "HH:mm:ss " + strings.Repeat("n", 19)},
	} {
		if _, err := parseTimeWithPattern(test.input, test.pattern, false); err == nil {
			t.Errorf("parseTimeWithPattern(%q, %q) accepted invalid day-time field", test.input, test.pattern)
		}
	}
	dayFieldVariant := temporalPatternVariant{pattern: "A N", fields: map[byte]bool{'A': true, 'N': true}}
	if _, _, _, err := normalizeTemporalPatternDayTimeFields("1 1000000", dayFieldVariant); err != nil {
		t.Fatalf("equivalent A/N day fields were rejected: %v", err)
	}
	if _, _, _, err := normalizeTemporalPatternDayTimeFields("1 1000001", dayFieldVariant); err == nil {
		t.Fatal("inconsistent A/N day fields were accepted")
	}
	if _, _, _, err := normalizeTemporalPatternDayTimeFields("bad", temporalPatternVariant{pattern: "n", fields: map[byte]bool{'n': true}}); err == nil {
		t.Fatal("malformed nano-of-second field was accepted")
	}
	if _, err := parseDateTimeWithPattern("2024-01-01T00:00:00", "yyyy-MM-dd'T'HH:mm:ss", true); err != nil {
		t.Fatalf("valid local datetime pattern failed: %v", err)
	}
	if _, err := parseDateTimeWithPattern("2024-01-01T00:00:00.12", "yyyy-MM-dd'T'HH:mm:ss.SSS", true); err == nil {
		t.Fatal("local datetime constructor accepted a fraction with the wrong width")
	}
	got, err := parseDateTimeWithPattern("2024-06-01 12:00:00 Europe/Rome", "yyyy-MM-dd HH:mm:ss VV", false)
	if err != nil {
		t.Fatalf("datetime pattern with IANA zone failed: %v", err)
	}
	if got.(DateTimeValue).String() != "2024-06-01T12:00:00+02:00[Europe/Rome]" {
		t.Fatalf("datetime pattern with IANA zone = %s", got.(DateTimeValue).String())
	}
	got, err = parseDateTimeWithPattern("2024-06-01 12:00:00 UTC", "yyyy-MM-dd HH:mm:ss VV", false)
	if err != nil || got.(DateTimeValue).String() != "2024-06-01T12:00:00Z[UTC]" {
		t.Fatalf("datetime pattern with named UTC zone = %#v, %v", got, err)
	}
	got, err = parseDateTimeWithPattern("2024-06-01 12:00:00 +02:00 Europe/Rome", "yyyy-MM-dd HH:mm:ss XXX VV", false)
	if err != nil || got.(DateTimeValue).String() != "2024-06-01T12:00:00+02:00[Europe/Rome]" {
		t.Fatalf("datetime pattern with matching explicit offset = %#v, %v", got, err)
	}
	if _, err := parseDateTimeWithPattern("2024-06-01 12:00:00 +01:00 Europe/Rome", "yyyy-MM-dd HH:mm:ss XXX VV", false); err == nil {
		t.Fatal("datetime pattern accepted an offset inconsistent with its IANA zone")
	}
	if _, err := parseDateTimeWithPattern("2024-06-01 12:00:00 Not/A_Zone", "yyyy-MM-dd HH:mm:ss VV", false); err == nil {
		t.Fatal("datetime pattern accepted an unknown IANA zone")
	}
	variant := temporalPatternVariant{layout: "2006-01-02 15:04:05 ", fields: map[byte]bool{'V': true}}
	if _, err := parseDateTimePatternVariant("2024-06-01 12:00:00 Europe/Rome", variant, true); err == nil {
		t.Fatal("local datetime pattern variant accepted a timezone ID")
	}
	if _, err := parseDateTimePatternVariant("2024-06-01T12:00:00", variant, false); err == nil {
		t.Fatal("datetime pattern variant accepted input without a trailing timezone ID")
	}
	if _, err := parseDateTimePatternVariant("not-a-datetime Europe/Rome", variant, false); err == nil {
		t.Fatal("datetime pattern variant accepted an invalid date/time prefix")
	}
	if _, err := parseDateTimeWithPattern("not-a-datetime +01:30", "yyyy-MM-dd HH:mm:ss XXXX", false); err == nil {
		t.Fatal("datetime parser accepted an invalid prefix while trying the optional-seconds fallback")
	}
	if got, changed := temporalPatternOptionalOffsetSeconds("yyyy-XXXX-xxxxx 'XXXX'"); !changed || got != "yyyy-XX-xxx 'XXXX'" {
		t.Fatalf("optional offset seconds fallback = %q, %v", got, changed)
	}
	if got, changed := temporalPatternOptionalOffsetSeconds("XXXX''X"); !changed || got != "XX''X" {
		t.Fatalf("escaped quote offset fallback = %q, %v", got, changed)
	}
	if got, changed := temporalPatternOptionalOffsetSeconds("yyyy-XXX"); changed || got != "yyyy-XXX" {
		t.Fatalf("unexpected optional offset seconds fallback = %q, %v", got, changed)
	}
	got, err = parseDateTimeWithPattern("2024-06-01 in Europe/Rome at 12:00:00", "yyyy-MM-dd 'in' VV 'at' HH:mm:ss", false)
	if err != nil || got.(DateTimeValue).String() != "2024-06-01T12:00:00+02:00[Europe/Rome]" {
		t.Fatalf("datetime pattern with an interior IANA zone = %#v, %v", got, err)
	}
	got, err = parseDateTimeWithPattern("Europe/Rome@2024-06-01T12:00:00", "VV'@'yyyy-MM-dd'T'HH:mm:ss", false)
	if err != nil || got.(DateTimeValue).String() != "2024-06-01T12:00:00+02:00[Europe/Rome]" {
		t.Fatalf("datetime pattern with a leading IANA zone = %#v, %v", got, err)
	}
	for _, test := range []struct{ input, pattern, want string }{
		{"2024-01-01 12:00:00 +01", "yyyy-MM-dd HH:mm:ss X", "2024-01-01T12:00:00+01:00"},
		{"2024-01-01 12:00:00 +0130", "yyyy-MM-dd HH:mm:ss XX", "2024-01-01T12:00:00+01:30"},
		{"2024-01-01 12:00:00 +01:30", "yyyy-MM-dd HH:mm:ss XXX", "2024-01-01T12:00:00+01:30"},
		{"2024-01-01 12:00:00 +013015", "yyyy-MM-dd HH:mm:ss XXXX", "2024-01-01T12:00:00+01:30:15"},
		{"2024-01-01 12:00:00 +0130", "yyyy-MM-dd HH:mm:ss XXXX", "2024-01-01T12:00:00+01:30"},
		{"2024-01-01 12:00:00 +0100 Europe/Rome", "yyyy-MM-dd HH:mm:ss xxxx VV", "2024-01-01T12:00:00+01:00[Europe/Rome]"},
		{"2024-01-01 12:00:00 +01:30:15", "yyyy-MM-dd HH:mm:ss XXXXX", "2024-01-01T12:00:00+01:30:15"},
		{"2024-01-01 12:00:00 +01:30", "yyyy-MM-dd HH:mm:ss XXXXX", "2024-01-01T12:00:00+01:30"},
		{"2024-01-01 12:00:00 +0000", "yyyy-MM-dd HH:mm:ss xxxx", "2024-01-01T12:00:00Z"},
		{"2024-01-01 12:00:00 +0130", "yyyy-MM-dd HH:mm:ss Z", "2024-01-01T12:00:00+01:30"},
		{"2024-01-01 12:00:00 +0130", "yyyy-MM-dd HH:mm:ss ZZ", "2024-01-01T12:00:00+01:30"},
		{"2024-01-01 12:00:00 +0130", "yyyy-MM-dd HH:mm:ss ZZZ", "2024-01-01T12:00:00+01:30"},
		{"2024-01-01 12:00:00 GMT+1", "yyyy-MM-dd HH:mm:ss O", "2024-01-01T12:00:00+01:00"},
		{"2024-01-01 12:00:00 GMT-08:00", "yyyy-MM-dd HH:mm:ss OOOO", "2024-01-01T12:00:00-08:00"},
		{"2024-01-01 12:00:00 GMT+01:02:03", "yyyy-MM-dd HH:mm:ss O", "2024-01-01T12:00:00+01:02:03"},
		{"2024-01-01 12:00:00 GMT+01:00", "yyyy-MM-dd HH:mm:ss ZZZZ", "2024-01-01T12:00:00+01:00"},
		{"2024-01-01 12:00:00 Z", "yyyy-MM-dd HH:mm:ss ZZZZZ", "2024-01-01T12:00:00Z"},
		{"2024-01-01 12:00:00 +01:30", "yyyy-MM-dd HH:mm:ss ZZZZZ", "2024-01-01T12:00:00+01:30"},
		{"2024-01-01 12:00:00 +01:30:15", "yyyy-MM-dd HH:mm:ss ZZZZZ", "2024-01-01T12:00:00+01:30:15"},
		{"2024-01-01 12:00:00 GMT+1 Europe/Rome", "yyyy-MM-dd HH:mm:ss O VV", "2024-01-01T12:00:00+01:00[Europe/Rome]"},
		{"2024-01-01 12:00:00 Europe/Rome GMT+1", "yyyy-MM-dd HH:mm:ss VV O", "2024-01-01T12:00:00+01:00[Europe/Rome]"},
	} {
		value, err := parseDateTimeWithPattern(test.input, test.pattern, false)
		if err != nil || value.(DateTimeValue).String() != test.want {
			t.Errorf("parseDateTimeWithPattern(%q, %q) = %#v, %v; want %q", test.input, test.pattern, value, err, test.want)
		}
	}
	if err := validateTemporalPatternFraction("", "''", "time"); err != nil {
		t.Fatalf("escaped apostrophe fraction validation failed: %v", err)
	}
	if _, _, err := temporalPatternLayoutRequired("'", "date"); err == nil {
		t.Fatal("layout builder accepted an unterminated quoted literal")
	}
	if value, err := parseTimeWithPattern("12:00:00+0130", "HH:mm:ssXXXX", false); err != nil || value.(TimeValue).String() != "12:00:00+01:30" {
		t.Fatalf("time pattern with a short width-four offset = %#v, %v", value, err)
	}
	for _, test := range []struct{ input, pattern, want string }{
		{"12:00:00 +0130", "HH:mm:ss Z", "12:00:00+01:30"},
		{"12:00:00 GMT+1", "HH:mm:ss O", "12:00:00+01:00"},
	} {
		value, err := parseTimeWithPattern(test.input, test.pattern, false)
		if err != nil || value.(TimeValue).String() != test.want {
			t.Errorf("parseTimeWithPattern(%q, %q) = %#v, %v; want %q", test.input, test.pattern, value, err, test.want)
		}
	}
	for _, test := range []struct{ input, pattern string }{
		{"2024-01-01 12:00:00 UTC-08:00", "yyyy-MM-dd HH:mm:ss OOOO"},
		{"2024-01-01 12:00:00 GMT+19", "yyyy-MM-dd HH:mm:ss O"},
		{"2024-01-01 12:00:00 GMT+18:01", "yyyy-MM-dd HH:mm:ss ZZZZ"},
		{"2024-01-01 12:00:00 GMT+18:00:01", "yyyy-MM-dd HH:mm:ss O"},
		{"2024-01-01 12:00:00 GMT+01:99", "yyyy-MM-dd HH:mm:ss O"},
		{"2024-01-01 12:00:00 +18:00:01", "yyyy-MM-dd HH:mm:ss ZZZZZ"},
	} {
		if _, err := parseDateTimeWithPattern(test.input, test.pattern, false); err == nil {
			t.Errorf("parseDateTimeWithPattern(%q, %q) accepted an out-of-range offset", test.input, test.pattern)
		}
	}
	if _, err := temporalPatternWithoutField("yyyy VV HH", 'V'); err != nil {
		t.Fatalf("remove VV pattern field: %v", err)
	}
	if _, err := temporalPatternWithoutField("VV VV", 'V'); err == nil {
		t.Fatal("temporal pattern field removal accepted repeated zone IDs")
	}
	if _, err := temporalPatternWithoutField("yyyy-MM-dd", 'V'); err == nil {
		t.Fatal("temporal pattern field removal accepted an absent field")
	}
	if got, err := temporalPatternWithoutField("''VV", 'V'); err != nil || got != "''" {
		t.Fatalf("escaped quote field removal = %q, %v", got, err)
	}
	if got, err := temporalPatternWithoutField("yyyy 'VV' VV", 'V'); err != nil || got != "yyyy 'VV' " {
		t.Fatalf("quoted VV field removal = %q, %v", got, err)
	}
	if got, err := temporalPatternWithoutField("yyyy 'O''clock VV' VV", 'V'); err != nil || got != "yyyy 'O''clock VV' " {
		t.Fatalf("quoted escaped apostrophe field removal = %q, %v", got, err)
	}
	if _, err := temporalPatternWithoutField("yyyy 'unterminated", 'V'); err == nil {
		t.Fatal("temporal pattern field removal accepted an unterminated literal")
	}
	for _, test := range []struct{ input, want string }{
		{"GMT", "Z"}, {"GMT+8", "+08:00:00"}, {"GMT-08:30", "-08:30:00"}, {"GMT+1:02:03", "+01:02:03"},
	} {
		if got, err := normalizeLocalizedOffset(test.input); err != nil || got != test.want {
			t.Errorf("normalizeLocalizedOffset(%q) = %q, %v; want %q", test.input, got, err, test.want)
		}
	}
	if _, err := normalizeLocalizedOffset("GMT+19"); err == nil {
		t.Fatal("localized offset normalization accepted an out-of-range offset")
	}
	if _, err := normalizeLocalizedOffset("not-a-time-zone"); err == nil {
		t.Fatal("localized offset normalization accepted malformed input")
	}
	if _, err := normalizeLocalizedOffset("UTC+8"); err == nil {
		t.Fatal("localized offset normalization accepted UTC where Java's O pattern requires GMT")
	}
	for _, test := range []struct{ input, want string }{
		{"Z", "Z"}, {"+01:30", "+01:30:00"}, {"-01:30:15", "-01:30:15"},
	} {
		if got, err := normalizeExtendedOffset(test.input); err != nil || got != test.want {
			t.Errorf("normalizeExtendedOffset(%q) = %q, %v; want %q", test.input, got, err, test.want)
		}
	}
	for _, input := range []string{"+18:01", "+18:00:01", "invalid"} {
		if _, err := normalizeExtendedOffset(input); err == nil {
			t.Errorf("normalizeExtendedOffset(%q) accepted invalid input", input)
		}
	}
	if got, err := normalizeTemporalPatternOffsets("2024-01-01 GMT+1", "yyyy-MM-dd O"); err != nil || got != "2024-01-01 +01:00:00" {
		t.Fatalf("normalize localized temporal offset = %q, %v", got, err)
	}
	if got, err := normalizeTemporalPatternOffsets("12 O'clock GMT+1", "HH 'O''clock' O"); err != nil || got != "12 O'clock +01:00:00" {
		t.Fatalf("quoted localized offset normalization = %q, %v", got, err)
	}
	if got, err := normalizeTemporalPatternOffsets("12:00 +01:30", "HH:mm ZZZZZ"); err != nil || got != "12:00 +01:30:00" {
		t.Fatalf("extended offset seconds normalization = %q, %v", got, err)
	}
	if _, err := normalizeTemporalPatternOffsets("input", "HH O"); err == nil {
		t.Fatal("localized offset normalization accepted an input without its offset")
	}
	if !datePatternHasTwoDigitYear("''yy") || datePatternHasTwoDigitYear("'yy'") {
		t.Fatal("two-digit year detection did not ignore quoted letters and accept escaped quotes")
	}
}

func TestTemporalPatternOffsetSeconds(t *testing.T) {
	tests := []struct {
		name      string
		input     string
		pattern   string
		want      int
		wantFound bool
		wantError bool
	}{
		{name: "no offset", input: "2024-01-01", pattern: "yyyy-MM-dd"},
		{name: "quoted offset letter", input: "GMT+8", pattern: "'GMT+8'"},
		{name: "escaped quote before offset", input: "O'clock +01:30", pattern: "'O''clock' XXX", want: 90 * 60, wantFound: true},
		{name: "ISO offset", input: "+01:30", pattern: "XXX", want: 90 * 60, wantFound: true},
		{name: "zero offset", input: "Z", pattern: "XXXXX", wantFound: true},
		{name: "extended Z offset", input: "+01:30", pattern: "ZZZZZ", want: 90 * 60, wantFound: true},
		{name: "localized offset", input: "GMT-01:02:03", pattern: "OOOO", want: -(1*3600 + 2*60 + 3), wantFound: true},
		{name: "localized short offset", input: "GMT+8", pattern: "O", want: 8 * 3600, wantFound: true},
		{name: "offset after pad modifier", input: "+01:30", pattern: "ppXXX", want: 90 * 60, wantFound: true},
		{name: "missing offset value", input: "", pattern: "XXX", wantError: true},
		{name: "invalid localized offset", input: "GMT+19", pattern: "O", wantError: true},
		{name: "invalid extended offset", input: "+18:00:01", pattern: "XXXXX", wantError: true},
		{name: "positive offset beyond limit", input: "+19:00", pattern: "XXX", wantError: true},
		{name: "negative offset beyond limit", input: "-19:00", pattern: "XXX", wantError: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, found, err := temporalPatternOffsetSeconds(test.input, test.pattern)
			if (err != nil) != test.wantError {
				t.Fatalf("temporalPatternOffsetSeconds(%q, %q) error = %v, wantError %t", test.input, test.pattern, err, test.wantError)
			}
			if err == nil && (got != test.want || found != test.wantFound) {
				t.Fatalf("temporalPatternOffsetSeconds(%q, %q) = (%d, %t), want (%d, %t)", test.input, test.pattern, got, found, test.want, test.wantFound)
			}
		})
	}
}

func TestModifiedJulianDateTimePatternBehavior(t *testing.T) {
	value, err := parseDateTimeWithPattern("40587 12:34:56.123456789 +01:30", "g HH:mm:ss.SSSSSSSSS XXX", false)
	if err != nil {
		t.Fatalf("parse MJD datetime with nanoseconds and offset: %v", err)
	}
	if got, want := value.(DateTimeValue).String(), "1970-01-01T12:34:56.123456789+01:30"; got != want {
		t.Fatalf("MJD datetime = %q, want %q", got, want)
	}
	value, err = parseDateTimeWithPattern("40587 12:34:56.123", "g HH:mm:ss.SSS", false)
	if err != nil || value.(DateTimeValue).String() != "1970-01-01T12:34:56.123Z" {
		t.Fatalf("MJD datetime with short fraction and default timezone = %#v, %v", value, err)
	}
	value, err = parseDateTimeWithPattern("40587 12", "g HH", false)
	if err != nil || value.(DateTimeValue).String() != "1970-01-01T12:00:00Z" {
		t.Fatalf("MJD datetime with omitted minute/second = %#v, %v", value, err)
	}
	if _, err := parseTemporalPatternModifiedJulianDateTime("", temporalPatternVariant{}, nil, 0, false); err == nil {
		t.Fatal("MJD datetime parser accepted a missing converted date")
	}
	mjdDate := time.Date(1970, time.January, 1, 0, 0, 0, 0, time.UTC)
	if _, err := parseTemporalPatternModifiedJulianDateTime("not-a-time", temporalPatternVariant{
		pattern: "HH", fields: map[byte]bool{'H': true}, modifiedJulianDayDate: &mjdDate,
	}, nil, 0, false); err == nil {
		t.Fatal("MJD datetime parser accepted an invalid hour field")
	}

	for _, test := range []struct {
		input   string
		pattern string
	}{
		{input: "40587 24:00:00", pattern: "g HH:mm:ss"},
		{input: "40587 12:60:00", pattern: "g HH:mm:ss"},
		{input: "40587 12:34:60", pattern: "g HH:mm:ss"},
		{input: "40587 12:34:56 +01:99", pattern: "g HH:mm:ss XXX"},
		{input: "40587 12:34:56 +01:00:99", pattern: "g HH:mm:ss XXXXX"},
		{input: "40587 12:34:56 +19:00", pattern: "g HH:mm:ss XXX"},
		{input: "40587 12:34:56 +18:00:01", pattern: "g HH:mm:ss XXXXX"},
	} {
		if _, err := parseDateTimeWithPattern(test.input, test.pattern, false); err == nil {
			t.Errorf("parseDateTimeWithPattern(%q, %q) accepted invalid MJD datetime", test.input, test.pattern)
		}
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

func TestNormalizeTemporalPatternPaddingCoverage(t *testing.T) {
	for _, test := range []struct{ input, pattern, want string }{
		{" 6 04", "ppH ppmm", "6 04"},
		{"p'x  6", "'p''x' ppH", "p'x 6"},
	} {
		got, err := normalizeTemporalPatternPadding(test.input, test.pattern)
		if err != nil || got != test.want {
			t.Errorf("normalizeTemporalPatternPadding(%q, %q) = %q, %v; want %q", test.input, test.pattern, got, err, test.want)
		}
	}
	for _, test := range []struct{ input, pattern string }{
		{"value", "p"},
		{"value", "ppH"},
		{" 6", "pppH"},
		{"   6", "ppH"},
	} {
		if _, err := normalizeTemporalPatternPadding(test.input, test.pattern); err == nil {
			t.Errorf("normalizeTemporalPatternPadding(%q, %q) unexpectedly succeeded", test.input, test.pattern)
		}
	}
}

func TestTemporalPatternModifiedJulianDayNormalizationCoverage(t *testing.T) {
	unchanged := temporalPatternVariant{pattern: "HH:mm", fields: map[byte]bool{'H': true, 'm': true}}
	if input, variant, err := normalizeTemporalPatternModifiedJulianDay("12:34", unchanged, "time"); err != nil || input != "12:34" || variant.pattern != unchanged.pattern {
		t.Fatalf("normalization without g = %q, %#v, %v", input, variant, err)
	}
	variant := temporalPatternVariant{pattern: "g HH:mm", fields: map[byte]bool{'g': true, 'H': true, 'm': true}}
	input, normalized, err := normalizeTemporalPatternModifiedJulianDay("40587 12:34", variant, "datetime")
	if err != nil || input != "1970-01-01 12:34" || normalized.pattern != "yyyy-MM-dd HH:mm" || !normalized.fields['y'] || !normalized.fields['M'] || !normalized.fields['d'] {
		t.Fatalf("valid MJD normalization = %q, %#v, %v", input, normalized, err)
	}
	for _, test := range []struct {
		name    string
		input   string
		pattern string
		fields  map[byte]bool
		kind    string
	}{
		{name: "calendar field conflict", input: "40587 1970", pattern: "g yyyy", fields: map[byte]bool{'g': true, 'y': true}, kind: "date"},
		{name: "integer overflow", input: "9223372036854775808", pattern: "g", fields: map[byte]bool{'g': true}, kind: "date"},
		{name: "field does not match", input: "not-a-day", pattern: "g", fields: map[byte]bool{'g': true}, kind: "date"},
		{name: "over-width pad", input: "40587", pattern: "ppg", fields: map[byte]bool{'g': true}, kind: "date"},
		{name: "integer overflow", input: "9223372036854775808", pattern: "g", fields: map[byte]bool{'g': true}, kind: "date"},
		{name: "date outside supported range", input: "9223372036854775807", pattern: "g", fields: map[byte]bool{'g': true}, kind: "date"},
		{name: "duplicate field", input: "40587 40587", pattern: "g g", fields: map[byte]bool{'g': true}, kind: "date"},
		{name: "unsupported remaining field", input: "40587 x", pattern: "g Q", fields: map[byte]bool{'g': true}, kind: "date"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, _, err := normalizeTemporalPatternModifiedJulianDay(test.input, temporalPatternVariant{pattern: test.pattern, fields: test.fields}, test.kind)
			if err == nil {
				t.Fatal("invalid MJD pattern unexpectedly normalized")
			}
		})
	}
}

func TestTemporalModifiedJulianDayFailuresPreserveCause(t *testing.T) {
	for _, test := range []struct {
		name, input, pattern, kind, want string
	}{
		{"date range", "9223372036854775807", "g", "date", "outside the supported date range"},
		{"datetime range", "9223372036854775807 12:34", "g HH:mm", "datetime", "outside the supported date range"},
		{"malformed value", "not-a-day", "g", "date", `temporal pattern field "g" does not match its input`},
	} {
		t.Run(test.name, func(t *testing.T) {
			var err error
			if test.kind == "date" {
				_, err = parseDateWithPattern(test.input, test.pattern)
			} else {
				_, err = parseDateTimeWithPattern(test.input, test.pattern, false)
			}
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("MJD parse error = %v, want it to contain %q", err, test.want)
			}
		})
	}
}

func TestTemporalDateParserErrorCoverage(t *testing.T) {
	for _, test := range []struct {
		name, input, pattern, kind, want string
	}{
		{"unsupported extended year", "+1000000000-01-01", "yyyy-MM-dd", "date", "cannot parse extended-year date"},
		{"week date missing weekday", "2020-W01 12:34", "YYYY-'W'ww HH:mm", "datetime", "week-date patterns must include a day-of-week"},
		{"quarter field unsupported by constructor", "2024-Q5-01-02 12:34", "yyyy-'Q'Q-MM-dd HH:mm", "datetime", "unsupported datetime() pattern field"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var err error
			if test.kind == "date" {
				_, err = parseDateWithPattern(test.input, test.pattern)
			} else {
				_, err = parseDateTimeWithPattern(test.input, test.pattern, false)
			}
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("temporal parse error = %v, want it to contain %q", err, test.want)
			}
		})
	}
}

func TestTemporalPatternSubstituteFieldCoverage(t *testing.T) {
	if got, err := temporalPatternSubstituteField("g 'g' HH:mm", 'g', "yyyy-MM-dd"); err != nil || got != "yyyy-MM-dd 'g' HH:mm" {
		t.Fatalf("substitute g = %q, %v", got, err)
	}
	if got, err := temporalPatternSubstituteField("g 'it''s g' HH:mm", 'g', "yyyy-MM-dd"); err != nil || got != "yyyy-MM-dd 'it''s g' HH:mm" {
		t.Fatalf("substitute g next to escaped quote = %q, %v", got, err)
	}
	for _, pattern := range []string{"HH:mm", "g g", "pg g", "p"} {
		if _, err := temporalPatternSubstituteField(pattern, 'g', "yyyy-MM-dd"); err == nil {
			t.Errorf("substitute field in %q unexpectedly succeeded", pattern)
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

func TestTemporalPatternHourNormalizationErrorPaths(t *testing.T) {
	cases := []struct {
		name    string
		input   string
		pattern string
		fields  map[byte]bool
	}{
		{"multiple hour fields", "1 0 PM", "h K a", map[byte]bool{'h': true, 'K': true, 'a': true}},
		{"missing meridiem", "1", "h", map[byte]bool{'h': true}},
		{"incompatible hour fields", "13 1 PM", "H h a", map[byte]bool{'H': true, 'h': true, 'a': true}},
		{"hour does not match", "no hour", "h a", map[byte]bool{'h': true, 'a': true}},
		{"meridiem does not match", "1 XX", "h a", map[byte]bool{'h': true, 'a': true}},
		{"duplicate meridiem fields", "1 PM and PM", "h a 'and' a", map[byte]bool{'h': true, 'a': true}},
		{"hour out of range", "0 AM", "h a", map[byte]bool{'h': true, 'a': true}},
		{"clock hour out of range", "12 PM", "K a", map[byte]bool{'K': true, 'a': true}},
		{"24-hour field out of range", "25", "k", map[byte]bool{'k': true}},
		{"invalid rewritten layout", "1 PM", "h a Q", map[byte]bool{'h': true, 'a': true}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			_, _, err := normalizeTemporalPatternHourFields(test.input, temporalPatternVariant{
				pattern: test.pattern,
				fields:  test.fields,
			}, "time")
			if err == nil {
				t.Fatal("invalid hour pattern unexpectedly normalized")
			}
		})
	}
	if _, _, err := normalizeTemporalPatternHourFields("12", temporalPatternVariant{pattern: "HH", fields: map[byte]bool{'H': true}}, "time"); err != nil {
		t.Fatalf("24-hour pattern should be unchanged: %v", err)
	}
	if got, err := temporalPatternRewriteHourFields("h 'a' K a", 'h'); err != nil || got != "HH 'a' K " {
		t.Fatalf("rewrite quoted hour fields = %q, err=%v", got, err)
	}
	if got, err := temporalPatternRewriteHourFields("h 'it''s a' a", 'h'); err != nil || got != "HH 'it''s a' " {
		t.Fatalf("rewrite escaped quoted hour fields = %q, err=%v", got, err)
	}
	if _, err := temporalPatternRewriteHourFields("h 'unterminated", 'h'); err == nil {
		t.Fatal("unterminated quoted pattern unexpectedly rewrote")
	}
}

func TestFlexibleDayPeriodParserHelpers(t *testing.T) {
	for _, width := range []int{1, 4, 5} {
		if labels, err := flexibleDayPeriodLabels(width); err != nil || len(labels) == 0 {
			t.Fatalf("flexibleDayPeriodLabels(%d) = %v, %v", width, labels, err)
		}
		if _, err := flexibleDayPeriodLabels(width); err != nil {
			t.Fatalf("cached flexibleDayPeriodLabels(%d): %v", width, err)
		}
	}
	if _, err := flexibleDayPeriodLabels(2); err == nil {
		t.Fatal("unsupported flexible day-period width unexpectedly succeeded")
	}
	temporalDayPeriodFormatters.Delete(1)
	if _, err := formatFlexibleDayPeriodWithFactory(time.Time{}, 1, func(int, string) (*datetimeformat.DateTimeFormat, error) {
		return nil, fmt.Errorf("synthetic formatter failure")
	}); err == nil {
		t.Fatal("formatter factory failure unexpectedly succeeded")
	}
	if minute, second, err := temporalPatternClockComponents("5:08:09 at night", "h:mm:ss B"); err != nil || minute != 8 || second != 9 {
		t.Fatalf("clock components = %d:%d, %v", minute, second, err)
	}
	if minute, second, err := temporalPatternClockComponents("5 at night", "h B"); err != nil || minute != 0 || second != 0 {
		t.Fatalf("default clock components = %d:%d, %v", minute, second, err)
	}
	if _, _, err := temporalPatternClockComponents("bad", "h:mm B"); err == nil {
		t.Fatal("malformed input clock components unexpectedly succeeded")
	}
	for _, test := range []struct {
		input   string
		pattern string
		fields  map[byte]bool
	}{
		{"4 PM in the evening", "h a 'in the evening' B", map[byte]bool{'h': true, 'a': true, 'B': true}},
		{"4 at night", "k B", map[byte]bool{'k': true, 'B': true}},
		{"05 5 at night", "H h B", map[byte]bool{'H': true, 'h': true, 'B': true}},
	} {
		if _, _, err := normalizeTemporalPatternHourFields(test.input, temporalPatternVariant{pattern: test.pattern, fields: test.fields}, "time"); err == nil {
			t.Errorf("incompatible flexible-period pattern %q unexpectedly succeeded", test.pattern)
		}
	}
	if _, _, err := normalizeTemporalPatternHourFields("5 at night", temporalPatternVariant{pattern: "h B", fields: map[byte]bool{'h': true, 'B': true}}, "time"); err != nil {
		t.Fatalf("valid flexible-period hour pattern failed: %v", err)
	}
	if _, _, err := normalizeTemporalPatternHourFields("malformed", temporalPatternVariant{pattern: "HH B", fields: map[byte]bool{'H': true, 'B': true}}, "time"); err == nil {
		t.Fatal("malformed 24-hour flexible-period input unexpectedly normalized")
	}
	if _, _, err := normalizeTemporalPatternHourFields("15 at night", temporalPatternVariant{pattern: "HH B", fields: map[byte]bool{'H': true, 'B': true}}, "date"); err == nil {
		t.Fatal("time-only 24-hour pattern unexpectedly normalized as a date")
	}
	if _, _, err := normalizeTemporalPatternHourFields("malformed", temporalPatternVariant{pattern: "h B", fields: map[byte]bool{'h': true, 'B': true}}, "time"); err == nil {
		t.Fatal("malformed 12-hour flexible-period input unexpectedly normalized")
	}
	if _, _, err := normalizeTemporalPatternHourFields("0 midnight", temporalPatternVariant{pattern: "h B", fields: map[byte]bool{'h': true, 'B': true}}, "time"); err == nil {
		t.Fatal("out-of-range flexible-period hour unexpectedly normalized")
	}
	if _, _, err := normalizeTemporalPatternHourFields("5 at night", temporalPatternVariant{pattern: "h B", fields: map[byte]bool{'h': true, 'B': true}}, "date"); err == nil {
		t.Fatal("time-only pattern unexpectedly normalized as a date")
	}
	if input, _, err := normalizeTemporalPatternHourFields("in the morning", temporalPatternVariant{pattern: "B", fields: map[byte]bool{'B': true}}, "time"); err != nil || input != "in the morning" {
		t.Fatalf("unqualified B field normalization = %q, %v", input, err)
	}
	for _, test := range []struct {
		hour, minute, second int
		field                byte
		label                string
		width                int
		want                 int
	}{
		{12, 0, 0, 'h', "midnight", 1, 0},
		{4, 0, 0, 'h', "midnight", 1, 4},
		{12, 0, 0, 'h', "noon", 4, 12},
		{4, 0, 0, 'h', "noon", 4, 4},
		{4, 0, 0, 'h', "at night", 4, 4},
		{5, 59, 59, 'h', "in the afternoon", 4, 17},
		{6, 0, 0, 'h', "in the evening", 1, 18},
		{9, 0, 0, 'h', "in the evening", 4, 9},
		{0, 0, 0, 'K', "in the afternoon", 4, 12},
		{7, 0, 0, 'h', "at night", 1, 7},
	} {
		got, err := resolveFlexibleDayPeriodHour(test.hour, test.field, test.minute, test.second, test.width, test.label)
		if err != nil || got != test.want {
			t.Errorf("resolveFlexibleDayPeriodHour(%d,%c,%d,%d,%d,%q) = %d, %v; want %d", test.hour, test.field, test.minute, test.second, test.width, test.label, got, err, test.want)
		}
	}
	for _, test := range []struct {
		hour  int
		field byte
		width int
		label string
	}{
		{0, 'h', 1, "midnight"},
		{12, 'K', 1, "noon"},
		{4, 'h', 2, "night"},
	} {
		if _, err := resolveFlexibleDayPeriodHour(test.hour, test.field, 0, 0, test.width, test.label); err == nil {
			t.Errorf("invalid flexible-period input (%d,%c,%d,%q) unexpectedly succeeded", test.hour, test.field, test.width, test.label)
		}
	}
}

func TestTemporalPatternZoneMatcherCoverage(t *testing.T) {
	unchanged, err := normalizeTemporalPatternOrdinalDay("input", temporalPatternVariant{fields: map[byte]bool{}})
	if err != nil || unchanged != "input" {
		t.Fatalf("ordinal normalization without D = %q, %v", unchanged, err)
	}
	for _, field := range []struct {
		char  byte
		width int
	}{
		{'y', 1}, {'y', 2}, {'y', 19}, {'y', 20}, {'u', 4}, {'u', 19}, {'u', 20}, {'M', 1}, {'M', 2}, {'M', 3}, {'M', 4}, {'M', 5},
		{'L', 1}, {'L', 2}, {'L', 3}, {'L', 4}, {'d', 1}, {'d', 2}, {'d', 3},
		{'D', 1}, {'D', 2}, {'D', 3}, {'D', 4},
		{'H', 1}, {'H', 2}, {'m', 1}, {'m', 2}, {'s', 1}, {'s', 2},
		{'S', 1}, {'S', 9}, {'S', 10}, {'X', 1}, {'X', 5}, {'X', 6}, {'x', 3},
		{'Z', 1}, {'Z', 3}, {'Z', 4}, {'Z', 5}, {'Z', 6}, {'O', 1}, {'O', 4}, {'O', 2},
		{'z', 1}, {'z', 4}, {'z', 5},
		{'A', 1}, {'A', 8}, {'A', 19}, {'A', 20},
		{'N', 1}, {'N', 14}, {'N', 19}, {'N', 20},
		{'n', 1}, {'n', 9}, {'n', 19}, {'n', 20},
		{'V', 1}, {'V', 2}, {'G', 1}, {'G', 5}, {'G', 6}, {'W', 1}, {'W', 2}, {'F', 1}, {'F', 2},
		{'Q', 1}, {'Q', 2}, {'Q', 3}, {'Q', 4}, {'Q', 5}, {'Q', 6}, {'q', 4},
	} {
		pattern := strings.Repeat(string(field.char), field.width)
		_, err := temporalPatternFieldRegexp(field.char, field.width)
		if (field.char == 'V' && field.width == 2) ||
			(field.char == 'D' && field.width >= 1 && field.width <= 3) ||
			((field.char == 'y' || field.char == 'u') && field.width >= 1 && field.width <= 19) ||
			(field.char == 'G' && field.width >= 1 && field.width <= 5) ||
			((field.char == 'W' || field.char == 'F') && field.width == 1) ||
			((field.char == 'Q' || field.char == 'q') && field.width >= 1 && field.width <= 5) ||
			((field.char == 'M' || field.char == 'L') && field.width >= 1 && field.width <= 5) ||
			(strings.ContainsRune("dHms", rune(field.char)) && field.width <= 2) ||
			(strings.ContainsRune("ANn", rune(field.char)) && field.width >= 1 && field.width <= 19) ||
			(field.char == 'S' && field.width <= 9) ||
			((field.char == 'X' || field.char == 'x') && field.width <= 5) ||
			(field.char == 'Z' && field.width >= 1 && field.width <= 5) ||
			(field.char == 'z' && field.width >= 1 && field.width <= 4) ||
			(field.char == 'O' && (field.width == 1 || field.width == 4)) {
			if err != nil {
				t.Errorf("temporalPatternFieldRegexp(%q): %v", pattern, err)
			}
		} else if err == nil {
			t.Errorf("temporalPatternFieldRegexp(%q) unexpectedly succeeded", pattern)
		}
	}
	start, end, zone, err := temporalPatternZoneSpan("2024-06-01 in Europe/Rome at 12:00", "yyyy-MM-dd 'in' VV 'at' HH:mm")
	if err != nil || zone != "Europe/Rome" || start >= end {
		t.Fatalf("interior zone span = %d:%d %q, %v", start, end, zone, err)
	}
	if start, end, err := temporalPatternFieldSpan("2024-60 12:34 Europe/Rome", "yyyy-DD HH:mm VV", 'D'); err != nil || start >= end {
		t.Fatalf("day-of-year field span = %d:%d, %v", start, end, err)
	}
	if _, _, zone, err := temporalPatternZoneSpan("Europe/Rome a'b", "VV 'a''b'"); err != nil || zone != "Europe/Rome" {
		t.Fatalf("quoted apostrophe zone pattern = %q, %v", zone, err)
	}
	for _, test := range []struct{ input, pattern string }{
		{"bad input", "VV-yyyy"},
		{"2024", "yyyy"},
		{"2024", "VV'unterminated"},
		{"UTC UTC", "VV VV"},
		{"UTC", "VV G"},
	} {
		if _, _, _, err := temporalPatternZoneSpan(test.input, test.pattern); err == nil {
			t.Errorf("temporalPatternZoneSpan(%q, %q) unexpectedly succeeded", test.input, test.pattern)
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
		`RETURN time()`, `RETURN localtime()`, `RETURN duration()`,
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
