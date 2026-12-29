package graph

import (
	"math"
	"testing"
)

func TestCompareNumbersUsesExactValues(t *testing.T) {
	for _, test := range []struct {
		left, right any
		want        int
	}{
		{int64(1<<53 + 1), float64(1 << 53), 1},
		{int64(-1<<53 - 1), float64(-1 << 53), -1},
		{int64(math.MaxInt64), float64(1 << 63), -1},
		{int64(math.MinInt64), float64(-1 << 63), 0},
		{int64(math.MinInt64), math.Inf(-1), 1},
		{int64(math.MaxInt64), math.Inf(1), -1},
		{int64(-1), -1.5, 1},
		{int64(1), 1.5, -1},
		{int64(0), math.Copysign(0, -1), 0},
	} {
		if got, ok := CompareNumbers(test.left, test.right); !ok || got != test.want {
			t.Errorf("CompareNumbers(%v, %v) = %d, %t, want %d", test.left, test.right, got, ok, test.want)
		}
		if got, ok := CompareNumbers(test.right, test.left); !ok || got != -test.want {
			t.Errorf("CompareNumbers(%v, %v) = %d, %t, want %d", test.right, test.left, got, ok, -test.want)
		}
	}
	for _, pair := range [][2]any{{math.NaN(), int64(1)}, {1.0, math.NaN()}, {"1", int64(1)}, {nil, 1.0}} {
		if _, ok := CompareNumbers(pair[0], pair[1]); ok {
			t.Errorf("CompareNumbers(%v, %v) has an order", pair[0], pair[1])
		}
	}
}

// NaN has no place in the order of an index, so it must not hide other values.
func TestIndexRangeSkipsNaN(t *testing.T) {
	values := map[string]any{"nan": math.NaN()}
	for i := int64(1); i <= 8; i++ {
		values[string(rune('0'+i))] = i
	}
	for range 100 {
		entries := buildPropertyValueOrder(map[string]map[string]map[string]any{"N": {"v": values}})["N"]["v"]
		if keys := propertyRangeKeys(entries, ">", int64(0)); len(keys) != 8 {
			t.Fatalf("v > 0 finds %v, want eight values", keys)
		}
		if keys := propertyRangeKeys(entries, "<=", int64(4)); len(keys) != 4 {
			t.Fatalf("v <= 4 finds %v, want four values", keys)
		}
	}
}
