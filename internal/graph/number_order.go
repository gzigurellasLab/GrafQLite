package graph

import (
	"cmp"
	"math"
)

// CompareNumbers orders two INTEGER (int64) or FLOAT (float64) values by their
// exact value. Above 2^53 not every INTEGER is a FLOAT, so converting one to
// the other can make different numbers look equal. It reports false for other
// types and for NaN, which has no order.
func CompareNumbers(left, right any) (int, bool) {
	if isNaN(left) || isNaN(right) {
		return 0, false
	}
	switch left := left.(type) {
	case int64:
		switch right := right.(type) {
		case int64:
			return cmp.Compare(left, right), true
		case float64:
			return compareIntegerWithFloat(left, right), true
		}
	case float64:
		switch right := right.(type) {
		case int64:
			return -compareIntegerWithFloat(right, left), true
		case float64:
			return cmp.Compare(left, right), true
		}
	}
	return 0, false
}

func isNaN(value any) bool {
	float, ok := value.(float64)
	return ok && math.IsNaN(float)
}

func compareIntegerWithFloat(integer int64, float float64) int {
	// 2^63 is the first FLOAT above every INTEGER, and -2^63 is an INTEGER.
	if float >= 1<<63 {
		return -1
	}
	if float < -1<<63 {
		return 1
	}
	whole := math.Trunc(float)
	if order := cmp.Compare(integer, int64(whole)); order != 0 {
		return order
	}
	return cmp.Compare(whole, float)
}
