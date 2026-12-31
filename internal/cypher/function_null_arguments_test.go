package cypher

import (
	"errors"
	"math"
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestFunctionsWithNullAndUnusualArguments(t *testing.T) {
	const point = "point({x: 1, y: 2})"
	for expression, want := range map[string]any{
		"left(null, 1)":                                     nil,
		"left('abc', null)":                                 nil,
		"right('abc', null)":                                nil,
		"left(null, -1)":                                    nil,
		"substring('abc', null)":                            nil,
		"substring('abc', 1, null)":                         nil,
		"substring('abc', -1, null)":                        nil,
		"substring(null, -1)":                               nil,
		"substring('é😀x', 1, 1)":                            "😀",
		"substring('abc', 5)":                               "",
		"substring('abc', 3, 1)":                            "",
		"tail(null)":                                        nil,
		"tail([])":                                          []any{},
		"point.distance('a', " + point + ")":                nil,
		"point.distance(" + point + ", null)":               nil,
		"point.withinBBox(1, " + point + ", " + point + ")": nil,

		"ceil(3)":                   3.0,
		"floor(3)":                  3.0,
		"floor(-0.5)":               -1.0,
		"ceil(9223372036854775807)": math.Pow(2, 63),
		"abs(-3)":                   int64(3),
		"abs(-3.5)":                 3.5,
	} {
		result, err := Exec(graph.New(), mustParse(t, "RETURN "+expression+" AS x"))
		if err != nil {
			t.Errorf("%s: %v", expression, err)
		} else if got := result.Rows[0][0]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %#v, want %#v", expression, got, want)
		}
	}
}

func TestNegativeLengthsAndPositions(t *testing.T) {
	for expression, function := range map[string]string{
		"left('abc', -1)":         "left",
		"right('abc', -1)":        "right",
		"substring('abc', -1)":    "substring",
		"substring('abc', 1, -1)": "substring",
	} {
		_, err := Exec(graph.New(), mustParse(t, "RETURN "+expression+" AS x"))
		var argument *ArgumentError
		if want := "cypher: Function argument to '" + function + "()' is out of range"; !errors.As(err, &argument) || err.Error() != want {
			t.Errorf("%s: error %v, want ArgumentError %q", expression, err, want)
		}
	}
}
