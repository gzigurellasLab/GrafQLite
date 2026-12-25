package cypher

import (
	"math"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestVectorConstructorValidationEdges(t *testing.T) {
	for _, args := range [][]any{
		{}, {int64(1)}, {[]any{int64(1)}, "2", "FLOAT32"},
		{[]any{int64(1)}, int64(0), "FLOAT32"}, {[]any{int64(1)}, int64(4097), "FLOAT32"},
		{[]any{int64(1)}, int64(1), int64(1)}, {[]any{int64(1)}, int64(1), "FLOAT128"},
		{[]any{int64(1)}, int64(2), "INTEGER8"}, {[]any{math.Inf(1)}, int64(1), "FLOAT64"},
		{[]any{math.NaN()}, int64(1), "FLOAT32"}, {[]any{float64(math.MaxFloat32) * 2}, int64(1), "FLOAT32"},
		{[]any{float64(1.5)}, int64(1), "INTEGER8"}, {[]any{int64(128)}, int64(1), "INTEGER8"},
		{[]any{"not numeric"}, int64(1), "FLOAT64"},
	} {
		if value, err := fnVector(args); err == nil || value != nil {
			t.Errorf("fnVector(%#v) = %#v, %v; want an error", args, value, err)
		}
	}
	if value, err := fnVector([]any{nil, int64(2), "FLOAT32"}); err != nil || value != nil {
		t.Fatalf("fnVector null propagation = %#v, %v", value, err)
	}
	value, err := fnVector([]any{[]any{int64(1), float64(2)}, int64(2), "float64"})
	vector, ok := value.(graph.Vector)
	if err != nil || !ok || vector.CoordinateType() != "FLOAT64" {
		t.Fatalf("fnVector valid FLOAT64 = %#v (%T), %v", value, value, err)
	}
}

func TestVectorIntegerAndDimensionAdapters(t *testing.T) {
	for _, test := range []struct {
		value any
		typ   string
		want  int64
		ok    bool
	}{
		{int(7), "INTEGER8", 7, true},
		{int64(-8), "INTEGER8", -8, true},
		{float32(3), "INTEGER16", 3, true},
		{float64(-4), "INTEGER32", -4, true},
		{float64(1.5), "INTEGER8", 0, false},
		{math.NaN(), "INTEGER8", 0, false},
		{math.Inf(1), "INTEGER8", 0, false},
		{float64(128), "INTEGER8", 0, false},
		{"7", "INTEGER8", 0, false},
		{int64(1), "INTEGER", 0, false},
	} {
		got, ok := vectorInteger(test.value, test.typ)
		if got != test.want || ok != test.ok {
			t.Errorf("vectorInteger(%#v, %q) = %d, %t; want %d, %t", test.value, test.typ, got, ok, test.want, test.ok)
		}
	}
	for _, value := range []any{int(2), int64(3)} {
		if _, ok := vectorDimension(value); !ok {
			t.Errorf("vectorDimension(%T(%v)) rejected integer dimension", value, value)
		}
	}
	if _, ok := vectorDimension(float64(2)); ok {
		t.Fatal("vectorDimension accepted a floating-point dimension")
	}
}

func TestVectorMetricArgumentAndNumericEdges(t *testing.T) {
	valid := []float32{1, 2}
	for _, test := range []struct {
		name string
		call func() (any, error)
	}{
		{"dimension arity", func() (any, error) { return fnVectorDimensionCount(nil) }},
		{"dimension invalid vector", func() (any, error) { return fnVectorDimensionCount([]any{"x"}) }},
		{"dimension non-finite", func() (any, error) { return fnVectorDimensionCount([]any{[]any{math.NaN()}}) }},
		{"distance arity", func() (any, error) { return fnVectorDistance(nil) }},
		{"distance invalid first", func() (any, error) { return fnVectorDistance([]any{"x", valid, "EUCLIDEAN"}) }},
		{"distance invalid second", func() (any, error) { return fnVectorDistance([]any{valid, "x", "EUCLIDEAN"}) }},
		{"distance dimension", func() (any, error) { return fnVectorDistance([]any{valid, []float32{1}, "EUCLIDEAN"}) }},
		{"distance metric type", func() (any, error) { return fnVectorDistance([]any{valid, valid, int64(1)}) }},
		{"distance metric name", func() (any, error) { return fnVectorDistance([]any{valid, valid, "UNKNOWN"}) }},
		{"distance zero cosine", func() (any, error) { return fnVectorDistance([]any{[]float32{0}, []float32{1}, "COSINE"}) }},
		{"norm arity", func() (any, error) { return fnVectorNorm(nil) }},
		{"norm invalid vector", func() (any, error) { return fnVectorNorm([]any{"x", "EUCLIDEAN"}) }},
		{"norm metric type", func() (any, error) { return fnVectorNorm([]any{valid, int64(1)}) }},
		{"norm metric name", func() (any, error) { return fnVectorNorm([]any{valid, "UNKNOWN"}) }},
		{"invalid vector coordinate", func() (any, error) {
			return fnVectorDistance([]any{[]float32{float32(math.Inf(1))}, []float32{1}, "EUCLIDEAN"})
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if value, err := test.call(); err == nil || value != nil {
				t.Errorf("got %#v, %v; want error", value, err)
			}
		})
	}
	if value, err := fnVectorDimensionCount([]any{valid}); err != nil || value != int64(2) {
		t.Errorf("vector dimension count = %#v, %v", value, err)
	}
	if value, err := fnVectorDistance([]any{nil, valid, "EUCLIDEAN"}); err != nil || value != nil {
		t.Errorf("vector_distance null propagation = %#v, %v", value, err)
	}
	if value, err := fnVectorNorm([]any{nil, "EUCLIDEAN"}); err != nil || value != nil {
		t.Errorf("vector_norm null propagation = %#v, %v", value, err)
	}
	for _, metric := range []string{"EUCLIDEAN", "EUCLIDEAN_SQUARED", "MANHATTAN", "COSINE", "DOT", "HAMMING"} {
		if value, err := fnVectorDistance([]any{valid, []float32{2, 1}, metric}); err != nil || value == nil {
			t.Errorf("vector_distance metric %s = %#v, %v", metric, value, err)
		}
	}
	if value, err := fnVectorNorm([]any{valid, "MANHATTAN"}); err != nil || value == nil {
		t.Errorf("Manhattan vector_norm = %#v, %v", value, err)
	}
}
