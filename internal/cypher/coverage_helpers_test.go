package cypher

import (
	"testing"
	"time"
)

func TestVectorAndLimitHelpers(t *testing.T) {
	for _, value := range []any{
		[]float32{1, 2},
		[]int64{1, 2},
		[]float64{1, 2},
		[]int{1, 2},
		[]any{int64(1), 2, float64(3), float32(4)},
	} {
		vec, ok := toFloat32Vec(value)
		if !ok || len(vec) != 2 && len(vec) != 4 {
			t.Fatalf("toFloat32Vec(%T) = %v, %v", value, vec, ok)
		}
	}
	if _, ok := toFloat32Vec([]any{struct{}{}}); ok {
		t.Fatal("unsupported vector element must be rejected")
	}
	if _, ok := toFloat32Vec("not a vector"); ok {
		t.Fatal("unsupported vector type must be rejected")
	}

	if distance, err := vectorDistance([]int64{1, 0}, []float64{1, 0}); err != nil || distance != 0 {
		t.Fatalf("vectorDistance equal vectors = %v, %v", distance, err)
	}
	for _, pair := range [][2]any{
		{"bad", []int64{1}},
		{[]int64{1}, "bad"},
		{[]int64{1}, []int64{1, 2}},
	} {
		if _, err := vectorDistance(pair[0], pair[1]); err == nil {
			t.Fatalf("vectorDistance(%T, %T) should fail", pair[0], pair[1])
		}
	}
}

func TestTemporalAccessorsAndDigitHelper(t *testing.T) {
	now := time.Date(2024, time.January, 2, 3, 4, 5, 0, time.UTC)
	if (DateValue{t: now}).Time() != now || (DateTimeValue{t: now}).Time() != now ||
		(LocalDateTimeValue{t: now}).Time() != now || (TimeValue{t: now}).Time() != now ||
		(LocalTimeValue{t: now}).Time() != now {
		t.Fatal("temporal Time accessors changed the stored instant")
	}
	if !isDigitRune('7') || isDigitRune('x') {
		t.Fatal("digit helper returned an incorrect result")
	}
}
