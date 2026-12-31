package cypher

import (
	"math"
	"testing"
)

func TestAverageOfDurations(t *testing.T) {
	g := fixture(t)
	for _, test := range []struct{ values, want string }{
		{"duration('PT100H')", "P4DT4H"},
		{"duration('PT100H'), duration('PT50H')", "P3DT3H"},
		{"duration('P1M40DT100H')", "P1M44DT4H"},
		{"duration('P-1DT25H')", "PT1H"},
		{"duration({seconds: 86400, nanoseconds: 1})", "P1DT0.000000001S"},
		{"duration('PT-100H')", "PT-100H"},
		{"duration('P1DT-25H')", "P1DT-25H"},
		{"duration('PT1H'), null, duration('PT2H')", "PT1H30M"},
	} {
		query := "UNWIND [" + test.values + "] AS d RETURN toString(avg(d))"
		if got := run(t, g, query).Rows[0][0]; got != test.want {
			t.Errorf("%s\n  gives %v, want %s", query, got, test.want)
		}
	}
	if got := run(t, g, "UNWIND [duration('PT100H')] AS d RETURN toString(sum(d))").Rows[0][0]; got != "PT100H" {
		t.Errorf("the sum is %v, want PT100H", got)
	}
}

// The digits are those of Neo4j 5.26 and 2026.11.
func TestAverageAndDeviationOfNumbers(t *testing.T) {
	g := fixture(t)
	for query, want := range map[string]float64{
		"UNWIND [1.0/0, 1, 2] AS x RETURN avg(x)":            math.Inf(1),
		"UNWIND [1.0/0, 1.0/0] AS x RETURN avg(x)":           math.Inf(1),
		"UNWIND [-1.0/0, 1] AS x RETURN avg(x)":              math.Inf(-1),
		"UNWIND [1.0/0, 1, -1.0/0] AS x RETURN avg(x)":       math.NaN(),
		"UNWIND [1.7e308, -1.7e308, 3] AS x RETURN avg(x)":   1, // 5.26 overflows here
		"UNWIND [1e308, -1e308, 1e308] AS x RETURN stdev(x)": math.NaN(),
		"UNWIND [1e308, 1e308, 1e308] AS x RETURN avg(x)":    1e308,
		"UNWIND [0.1, 0.2, 0.3] AS x RETURN avg(x)":          0.2,
		"UNWIND [1, 1e16, 1, -1e16] AS x RETURN avg(x)":      0.5,
		"UNWIND range(1, 1000) AS i RETURN avg(i * 0.1)":     50.049999999999294,
		"UNWIND range(1, 1000) AS i RETURN avg(i % 7)":       3.003000000000001,
		"UNWIND range(1, 1000) AS i RETURN stdev(i * 0.1)":   28.881943609575014,
		"UNWIND range(1, 1000) AS i RETURN stdevp(i * 0.1)":  28.867499025721024,
		"UNWIND range(1, 1000) AS i RETURN stdev(1.0 / i)":   0.03986843092550636,
		"UNWIND range(1, 1000) AS i RETURN stdev(i % 13)":    3.7405823017220126,
		"UNWIND [1e308, 1e308, -1e308] AS x RETURN stdev(x)": math.NaN(),
		"UNWIND [1, 2, 4, 5] AS x RETURN avg(x)":             3,
		"UNWIND [9223372036854775807, 1] AS x RETURN avg(x)": 4611686018427387904,
	} {
		got := run(t, g, query).Rows[0][0].(float64)
		if got != want && !(math.IsNaN(got) && math.IsNaN(want)) {
			t.Errorf("%s\n  gives %v, want %v", query, got, want)
		}
	}
}
