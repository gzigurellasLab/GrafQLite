package cypher

import (
	"math"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestDateTimeEpochFunctionsAcceptIntegerAndFloat(t *testing.T) {
	cases := []struct {
		name string
		call func() (any, error)
		want int64
	}{
		{"fromEpoch fractional components", func() (any, error) {
			return fnDateTimeFromEpoch([]any{float64(1.5), float64(2.25)})
		}, 1_500_000_002},
		{"fromEpoch negative fraction", func() (any, error) {
			return fnDateTimeFromEpoch([]any{float64(-1.5), int64(0)})
		}, -1_500_000_000},
		{"fromEpochMillis fractional", func() (any, error) {
			return fnDateTimeFromEpochMillis([]any{float64(-1.5)})
		}, -1_500_000},
		{"fromEpochMillis integer", func() (any, error) {
			return fnDateTimeFromEpochMillis([]any{int64(-1)})
		}, -1_000_000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.call()
			if err != nil {
				t.Fatal(err)
			}
			value, ok := got.(DateTimeValue)
			if !ok || value.t.UnixNano() != tc.want {
				t.Fatalf("got %#v, want epoch nanos %d", got, tc.want)
			}
		})
	}
}

func TestDateTimeEpochFunctionsNullTypeAndRangeBehavior(t *testing.T) {
	for _, tc := range []struct {
		name string
		call func() (any, error)
	}{
		{"fromEpoch null seconds", func() (any, error) { return fnDateTimeFromEpoch([]any{nil, int64(0)}) }},
		{"fromEpoch null nanos", func() (any, error) { return fnDateTimeFromEpoch([]any{int64(0), nil}) }},
		{"fromEpochMillis null", func() (any, error) { return fnDateTimeFromEpochMillis([]any{nil}) }},
	} {
		got, err := tc.call()
		if err != nil || got != nil {
			t.Errorf("%s = %#v, %v; want null, nil", tc.name, got, err)
		}
	}
	for _, tc := range []struct {
		name string
		call func() (any, error)
	}{
		{"fromEpoch bad seconds", func() (any, error) { return fnDateTimeFromEpoch([]any{"1", int64(0)}) }},
		{"fromEpoch bad nanos", func() (any, error) { return fnDateTimeFromEpoch([]any{int64(1), true}) }},
		{"fromEpoch infinite", func() (any, error) { return fnDateTimeFromEpoch([]any{math.Inf(1), int64(0)}) }},
		{"fromEpochMillis bad input", func() (any, error) { return fnDateTimeFromEpochMillis([]any{false}) }},
		{"fromEpochMillis out of range", func() (any, error) { return fnDateTimeFromEpochMillis([]any{math.Ldexp(1, 63) * 1e3}) }},
	} {
		if _, err := tc.call(); err == nil {
			t.Errorf("%s unexpectedly succeeded", tc.name)
		}
	}
}

func TestDateTimeEpochFunctionsThroughCypher(t *testing.T) {
	g := graph.New()
	result := run(t, g, `RETURN datetime.fromEpoch(1.5, 2.25) AS seconds, datetime.fromEpochMillis(-1.5) AS millis, datetime.fromEpoch(null, 0) AS missing`)
	if got := col(result, 0)[0]; got != "1970-01-01T00:00:01.500000002Z" {
		t.Fatalf("fractional seconds result = %#v", got)
	}
	if got := col(result, 1)[0]; got != "1969-12-31T23:59:59.9985Z" {
		t.Fatalf("fractional milliseconds result = %#v", got)
	}
	if got := col(result, 2)[0]; got != nil {
		t.Fatalf("null epoch input = %#v, want null", got)
	}
	for _, query := range []string{
		`RETURN datetime.fromEpoch('1', 0)`,
		`RETURN datetime.fromEpoch(1, true)`,
		`RETURN datetime.fromEpochMillis(false)`,
		`RETURN datetime.fromEpochSeconds(1)`,
		`RETURN datetime.fromMicroseconds(1)`,
		`RETURN localdatetime.fromEpoch(1, 0)`,
		`RETURN localdatetime.fromEpochMillis(1)`,
	} {
		if err := runErr(t, g, query); err == nil {
			t.Errorf("invalid epoch query succeeded: %s", query)
		}
	}
}

func TestDateTimeEpochFunctionCatalogSignatures(t *testing.T) {
	want := map[string]string{
		"datetime.fromepoch":       "datetime.fromepoch(seconds :: INTEGER | FLOAT, nanoseconds :: INTEGER | FLOAT) :: ZONED DATETIME",
		"datetime.fromepochmillis": "datetime.fromepochmillis(milliseconds :: INTEGER | FLOAT) :: ZONED DATETIME",
	}
	for _, function := range RegisteredFunctions() {
		if signature, ok := want[function.Name]; ok {
			if function.Signature != signature {
				t.Errorf("%s signature = %q, want %q", function.Name, function.Signature, signature)
			}
			delete(want, function.Name)
		}
	}
	if len(want) != 0 {
		t.Fatalf("epoch functions missing from catalog: %v", want)
	}
}
