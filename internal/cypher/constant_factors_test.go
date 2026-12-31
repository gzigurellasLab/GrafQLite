package cypher

import (
	"strings"
	"testing"
)

// Neo4j multiplies the constants of a product first. That changes the digits
// of a FLOAT and the parts of a DURATION.
func TestConstantFactorsAreMultipliedFirst(t *testing.T) {
	g := fixture(t)
	for expression, want := range map[string]any{
		"x * 0.1 * 0.2":                   0.014000000000000002,
		"0.1 * x * 0.2":                   0.014000000000000002,
		"0.2 * (0.1 * x)":                 0.014000000000000002,
		"x * -0.1 * -0.2":                 0.014000000000000002,
		"x * 0.1 * (0.1 + 0.1)":           0.014000000000000002,
		"x * 0.1 * two":                   0.013999999999999999, // not a constant
		"1.72 * 2.0 * 5.7 * 2.9 * y":      17.7981816,
		"x + 0.2 + 0.3":                   1.2,
		"big * 1e200 * 1e-200":            1e200,
		"toString(month * 0.5 * 2)":       "P1M",
		"toString(2 * (month * 0.5))":     "P1M",
		"toString(month * 1.5 * month2)":  "P2M30DT10H29M6S",
		"three * 4611686018427387904 * 0": int64(0),
		"zero * 4611686018427387904 * 4":  int64(0), // the constants alone overflow
		"x * 0.5 * null * 2":              nil,
	} {
		query := "WITH 0.7 AS x, 0.313 AS y, 0.2 AS two, 1e200 AS big, 3 AS three, 0 AS zero, duration('P1M') AS month, 2 AS month2 RETURN " + expression
		if got := run(t, g, query).Rows[0][0]; got != want {
			t.Errorf("%s gives %v, want %v", expression, got, want)
		}
	}
	long := "RETURN " + strings.Repeat("1 * ", 3000) + "1.5"
	if got := run(t, g, long).Rows[0][0]; got != 1.5 {
		t.Errorf("a long product gives %v", got)
	}
}
