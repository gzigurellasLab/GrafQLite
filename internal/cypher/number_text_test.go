package cypher

import (
	"math"
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The expected values are those on which Neo4j 5.26 and 2026.11 agree.
func TestNumbersToText(t *testing.T) {
	for number, want := range map[float64]string{
		1: "1.0", 100: "100.0", math.Copysign(0, -1): "-0.0", 0.001: "0.001", 0.0001: "1.0E-4",
		9999999: "9999999.0", 1e7: "1.0E7", 12345678.9: "1.23456789E7", 123456.789: "123456.789",
		1e21: "1.0E21", 1e-300: "1.0E-300", -2.5e-7: "-2.5E-7", math.Pow(2, 63): "9.223372036854776E18",
		math.MaxFloat64: "1.7976931348623157E308", math.SmallestNonzeroFloat64: "4.9E-324",
		math.Inf(1): "Infinity", math.Inf(-1): "-Infinity", math.NaN(): "NaN",
	} {
		result, err := ExecParams(graph.New(), mustParse(t, "RETURN toString($x), 'a' + $x, toStringList([$x])"), Params{"x": number})
		if err != nil {
			t.Fatal(err)
		}
		if got := result.Rows[0]; !reflect.DeepEqual(got, []any{want, "a" + want, []any{want}}) {
			t.Errorf("%g as text = %v, want %s", number, got, want)
		}
	}
}

func TestTextToNumbers(t *testing.T) {
	nan := math.NaN()
	for text, want := range map[string]any{
		"1f": 1.0, "1d": 1.0, "1.5F": 1.5, "0x1p3": 8.0, "0x1p3D": 8.0, "1e400": math.Inf(1), " 1.5 ": 1.5,
		"NaN": nan, "-NaN": nan, "+Infinity": math.Inf(1), "-Infinity": math.Inf(-1),
		"nan": nil, "inf": nil, "-INF": nil, "infinity": nil, "Infinityd": nil, "NaNf": nil, "1ff": nil, "f": nil, "1 f": nil,
	} {
		result, err := ExecParams(graph.New(), mustParse(t, "RETURN toFloat($x)"), Params{"x": text})
		if err != nil {
			t.Fatal(err)
		}
		got := result.Rows[0][0]
		if number, ok := got.(float64); ok && want == any(nil) || !ok && want != any(nil) || ok && number != want && !(math.IsNaN(number) && math.IsNaN(want.(float64))) {
			t.Errorf("toFloat(%q) = %v, want %v", text, got, want)
		}
	}
	result, err := Exec(graph.New(), mustParse(t, "RETURN toInteger(0.0 / 0.0), toIntegerList([true, false, 0.0 / 0.0, date()]), toBooleanList([2, 0, 1.5, 'x'])"))
	if err != nil {
		t.Fatal(err)
	}
	if want := []any{int64(0), []any{int64(1), int64(0), int64(0), nil}, []any{true, false, nil, nil}}; !reflect.DeepEqual(result.Rows[0], want) {
		t.Errorf("converted values = %v, want %v", result.Rows[0], want)
	}
}
