package cypher

import (
	"reflect"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestDurationPatternParsing(t *testing.T) {
	for _, test := range []struct {
		input, pattern string
		want           DurationValue
	}{
		{"5 hours 6 minutes", "h 'hours' m 'minutes'", DurationValue{Seconds: 18360}},
		{"3 years 2 quarters 1 month", "y 'years' q 'quarters' M 'month'", DurationValue{Months: 43}},
		{"2 weeks 3 days", "w 'weeks' d 'days'", DurationValue{Days: 17}},
		{"1.5 seconds", "s 'seconds'", DurationValue{Seconds: 1, Nanos: 500_000_000}},
		{"1.25", "s.SS", DurationValue{Seconds: 1, Nanos: 250_000_000}},
		{"-2 days", "d 'days'", DurationValue{Days: -2}},
		{"5'", "h''", DurationValue{Seconds: 18000}},
		{"5 foo'bar", "h 'foo''bar'", DurationValue{Seconds: 18000}},
		{"1 hour", "h 'minutes'", DurationValue{Seconds: 3600}},
		{"1 2 3 4 5 6 7 8 9", "Y u Q L W D H k K", DurationValue{Months: 49, Days: 41, Seconds: 86400}},
		{"1 2 3", "n N A", DurationValue{Nanos: 103_000_002}},
		{"9007199254740993", "s", DurationValue{Seconds: 9_007_199_254_740_993}},
	} {
		got, err := parseDurationWithPattern(test.input, test.pattern)
		if err != nil || got != test.want {
			t.Errorf("parseDurationWithPattern(%q, %q) = %#v, %v; want %#v", test.input, test.pattern, got, err, test.want)
		}
	}
}

func TestDurationPatternRejectsApproximationOverflow(t *testing.T) {
	if _, err := parseDurationWithPattern("9007199254740993", "d"); err == nil || !strings.Contains(err.Error(), "Invalid value for duration, will cause overflow") {
		t.Fatalf("overflowing day component error = %v, want duration overflow", err)
	}
	result, err := Exec(graph.New(), mustParse(t, `CYPHER 25 RETURN toString(duration('9007199254740993', 's'))`))
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"PT2501999792983H36M33S"}}) {
		t.Fatalf("large integral duration query = %#v, %v", result, err)
	}
	if _, err := Exec(graph.New(), mustParse(t, `CYPHER 25 RETURN duration('9007199254740993', 'd')`)); err == nil || !strings.Contains(err.Error(), "Invalid value for duration, will cause overflow") {
		t.Fatalf("overflowing duration query error = %v, want duration overflow", err)
	}
}

func TestDurationPatternFailuresAndCypherCall(t *testing.T) {
	if _, err := parseDurationWithPattern(strings.Repeat("9", 400), "h"); err == nil {
		t.Fatal("duration pattern accepted an out-of-range numeric component")
	}
	if _, _, err := compileDurationPattern(strings.Repeat("yq", 2500)); err == nil {
		t.Fatal("oversized duration pattern unexpectedly compiled")
	}
	for _, test := range []struct {
		input, pattern string
	}{
		{"1", "'unterminated"},
		{"abc", "h"},
		{"1", "h 'hours'"},
		{"1", "h x"},
		{"1", "'literal'"},
	} {
		if _, err := parseDurationWithPattern(test.input, test.pattern); err == nil {
			t.Errorf("parseDurationWithPattern(%q, %q) unexpectedly succeeded", test.input, test.pattern)
		}
	}

	for _, query := range []string{
		`CYPHER 25 RETURN duration({hours: 1}, 'h')`,
		`CYPHER 25 RETURN duration('1 hour', 1)`,
	} {
		parsed, err := Parse(query)
		if err != nil {
			t.Fatalf("Cypher 25 duration pattern should parse before argument validation: %s: %v", query, err)
		}
		if _, err := Exec(graph.New(), parsed); err == nil {
			t.Errorf("expected duration pattern query to fail at runtime: %s", query)
		}
	}
	for _, query := range []string{
		`CYPHER 25 RETURN duration("5 hours 6 minutes", "h 'hours' m 'minutes'")`,
	} {
		result, err := Exec(graph.New(), mustParse(t, query))
		if err != nil || len(result.RawRows) != 1 || result.RawRows[0][0] != (DurationValue{Seconds: 18360}) {
			t.Errorf("duration pattern query %q = %#v, %v", query, result, err)
		}
	}
	for _, query := range []string{
		`RETURN duration("5 hours 6 minutes", "h 'hours' m 'minutes'")`,
		`CYPHER 5 RETURN duration("5 hours 6 minutes", "h 'hours' m 'minutes'")`,
	} {
		if _, err := Exec(graph.New(), mustParse(t, query)); err == nil {
			t.Errorf("duration pattern query should be rejected outside Cypher 25: %s", query)
		}
	}
	if value, err := fnDuration(nil, []any{nil, "h"}); err != nil || value != nil {
		t.Errorf("duration null propagation = %#v, %v", value, err)
	}
	if _, err := fnDuration(nil, []any{"1", "h", "extra"}); err == nil {
		t.Error("duration() accepted more than two arguments")
	}
	if _, err := fnDuration(nil, []any{map[string]any{"unknown": int64(1)}}); err == nil {
		t.Error("duration() accepted an unknown map field")
	}
}

func TestCypher25DurationFormatFractionalComponentPattern(t *testing.T) {
	query := `CYPHER 25 RETURN format(duration({seconds: 18367, nanoseconds: 8009010}), 'A|N|SSS')`
	result, err := Exec(graph.New(), mustParse(t, query))
	if err != nil {
		t.Fatal(err)
	}
	if want := [][]any{{"18367008|9010|008"}}; !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("duration format result = %#v, want %#v", result.Rows, want)
	}
}

func TestDurationPatternCatalogSignature(t *testing.T) {
	for _, test := range []struct {
		version string
		want    string
		args    int
	}{
		{version: "5", want: "duration(input :: ANY) :: DURATION", args: 1},
		{version: "25", want: "duration(input :: ANY, pattern = DEFAULT_TEMPORAL_ARGUMENT :: STRING) :: DURATION", args: 2},
	} {
		found := false
		for _, function := range RegisteredFunctionsForCypherVersion(test.version) {
			if function.Name != "duration" {
				continue
			}
			found = true
			if function.Signature != test.want || len(function.ArgumentDescription) != test.args {
				t.Fatalf("Cypher %s duration() catalog entry = %#v; want signature %q with %d arguments", test.version, function, test.want, test.args)
			}
			if test.version == "25" {
				input, ok := function.ArgumentDescription[0].(map[string]any)
				if !ok || input["description"] != "Either a string representation of a duration value or a map optionally containing the following keys: 'years', 'months', 'weeks', 'days', 'hours', 'minutes', 'seconds', 'milliseconds', 'microseconds', or 'nanoseconds'." {
					t.Fatalf("Cypher 25 duration() input metadata = %#v; want the documented component-key list", function.ArgumentDescription[0])
				}
			}
			break
		}
		if !found {
			t.Fatalf("duration() is missing from the Cypher %s catalog", test.version)
		}
	}
}

// The results are those of Neo4j 2026.11.
func TestDurationPatternsWithOtherText(t *testing.T) {
	for _, test := range []struct{ input, pattern, want string }{
		{"P1D", "PdD", "P1D"},
		{"PT1H", "PTHH", "PT1H"},
		{"1h", "hh", "PT1H"},
		{"1E", "dE", "P1D"},
		{"1x2", "dxh", "P1DT2H"},
		{"1é", "dé", "P1D"},
		{"abc1", "abcd", "P1D"},
		{"G", "G", "PT0S"},
		{"1", "", "PT0S"},
		{"1", "''d", "P1D"},
		{"1y", "uy", "P1Y"},
		{"1", "dD", "P1D"},
		{"1 ", "d", "P1D"},
		{"1:2:3.5", "h:m:s.SSS", "PT1H2M3.5S"},
		{"1.05", "s.S", "PT1.05S"},
		{"5", "nnn", "PT0.5S"},
		{"1.1234567891", "s.S", "PT2.234567891S"},
	} {
		query := mustParse(t, "CYPHER 25 RETURN toString(duration($input, $pattern))")
		result, err := ExecParams(graph.New(), query, map[string]any{"input": test.input, "pattern": test.pattern})
		if err != nil {
			t.Errorf("duration(%q, %q): %v", test.input, test.pattern, err)
		} else if result.Rows[0][0] != test.want {
			t.Errorf("duration(%q, %q) = %v, want %s", test.input, test.pattern, result.Rows[0][0], test.want)
		}
	}
	for _, test := range []struct{ input, pattern string }{
		{"2020", "j"}, {"1", "dx"}, {"1 day", "d day"}, {"1y2", "yd"}, {"", "d"},
	} {
		query := mustParse(t, "CYPHER 25 RETURN duration($input, $pattern)")
		_, err := ExecParams(graph.New(), query, map[string]any{"input": test.input, "pattern": test.pattern})
		if err == nil || !strings.Contains(err.Error(), "does not match input") {
			t.Errorf("duration(%q, %q): %v", test.input, test.pattern, err)
		}
	}
}
