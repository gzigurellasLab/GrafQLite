package tck

import "testing"

type testTemporal string

func (v testTemporal) TemporalString() string { return string(v) }

func TestMatchesExpectedNormalizesNeo4jZeroTemporalSeconds(t *testing.T) {
	tests := []struct {
		name     string
		actual   testTemporal
		expected string
	}{
		{"local time", "10:35:00", "'10:35'"},
		{"zoned time", "10:35:00-08:00", "'10:35-08:00'"},
		{"local datetime", "1986-11-18T12:00:00", "'1986-11-18T12:00'"},
		{"zoned datetime", "1986-11-18T12:00:00Z", "'1986-11-18T12:00Z'"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			matched, err := matchesExpected(tt.actual, tt.expected, false)
			if err != nil {
				t.Fatal(err)
			}
			if !matched {
				t.Fatalf("matchesExpected(%q, %q) = false", tt.actual, tt.expected)
			}
		})
	}
}

func TestMatchesExpectedDoesNotNormalizeStringsOrNonzeroTemporalSeconds(t *testing.T) {
	for _, tt := range []struct {
		name     string
		actual   any
		expected string
	}{
		{"plain string", "10:35:00", "'10:35'"},
		{"nonzero seconds", testTemporal("10:35:01"), "'10:35'"},
		{"fractional seconds", testTemporal("10:35:00.1"), "'10:35'"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			matched, err := matchesExpected(tt.actual, tt.expected, false)
			if err != nil {
				t.Fatal(err)
			}
			if matched {
				t.Fatalf("matchesExpected(%v, %q) = true, want false", tt.actual, tt.expected)
			}
		})
	}
}

func TestNormalizeZeroTemporalSecondsLeavesNonClockValuesAlone(t *testing.T) {
	for _, value := range []string{"1986-11-18", "not-a-temporal", "10:35:00.1"} {
		if got := normalizeZeroTemporalSeconds(value); got != value {
			t.Errorf("normalizeZeroTemporalSeconds(%q) = %q", value, got)
		}
	}
}
