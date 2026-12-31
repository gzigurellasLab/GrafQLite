package cypher

import (
	"math"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The results are those of Neo4j 2026.11, which rounds the decimal digits that
// a number is written with.
func TestRoundsDecimalDigits(t *testing.T) {
	for expression, want := range map[string]float64{
		"round(1.005, 2)":                    1.01,
		"round(0.285, 2)":                    0.29,
		"round(2.675, 2)":                    2.68,
		"round(0.07, 2, 'UP')":               0.07,
		"round(0.29, 2, 'DOWN')":             0.29,
		"round(-0.07, 2, 'FLOOR')":           -0.07,
		"round(3.3000000000000003, 1, 'UP')": 3.4,
		"round(0.035, 2, 'HALF_DOWN')":       0.03,
		"round(0.045, 2, 'HALF_EVEN')":       0.04,
		"round(0.055, 2, 'HALF_EVEN')":       0.06,
		"round(9.96, 1)":                     10,
		"round(0.04, 1, 'CEILING')":          0.1,
		"round(0.04, 1)":                     0,
		"round(-0.04, 1)":                    0,
		"round(-0.0, 1)":                     0,
		"round(0.49999999999999994)":         0,
		"round(-2.5)":                        -2,
		"round(-2.5, 0)":                     -2,
		"round(-2.5, 0, 'HALF_UP')":          -3,
		"round(7.25, 0.0 / 0)":               7,
		"round(1.23456789, 400)":             1.23456789,
		"round(1e300, 2)":                    1e300,
		"round(1234567.8915, 3)":             1234567.892,
		"round(1.0 / 0, 1)":                  math.Inf(1),
		"round(1250, -2)":                    1300, // Neo4j has no negative precision
	} {
		result, err := Exec(graph.New(), mustParse(t, "RETURN "+expression+" AS x"))
		if err != nil {
			t.Errorf("%s: %v", expression, err)
		} else if got := result.Rows[0][0].(float64); got != want || math.Signbit(got) != math.Signbit(want) {
			t.Errorf("%s is %v, want %v", expression, got, want)
		}
	}
}
