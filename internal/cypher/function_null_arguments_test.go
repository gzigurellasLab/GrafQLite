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

// A null argument decides before the types of the others are checked.
func TestNullBesideWrongArgument(t *testing.T) {
	const values = "CYPHER 25 WITH [1, 'a', [], [1, 2]] AS l RETURN "
	for expression, want := range map[string]any{
		"btrim(l[0], null)":          nil,
		"ltrim(null, l[0])":          nil,
		"rtrim(l[0], null)":          nil,
		"trim(BOTH null FROM l[0])":  nil,
		"trim(BOTH l[0] FROM null)":  nil,
		"coll.zip(l[0], null)":       nil,
		"coll.hasAllOf(l[0], null)":  nil,
		"coll.hasAnyOf(null, l[0])":  nil,
		"coll.hasNoneOf(l[0], null)": nil,
		"coll.remove(l[2], null)":    nil,
		"l[3][l[1]..null]":           nil,
		"split('', l[0])":            []any{""},
		"split('', [l[0]])":          []any{""},
		"split('', [null])":          []any{""},
	} {
		if got := run(t, graph.New(), values+expression+" AS a").Rows[0][0]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %v, want %v", expression, got, want)
		}
	}
	for expression, want := range map[string]string{
		"trim(BOTH l[0] FROM l[0])": "Expected a string value for `trim`, but got: Long(1); consider converting it to a string with toString().",
		"trim(BOTH l[0] FROM 'a')":  "Expected a string value for `btrim`, but got: Long(1); consider converting it to a string with toString().",
		"split('a', l[0])":          "Expected a string value for `split`, but got: Long(1); consider converting it to a string with toString().",
		"coll.remove(l[2], l[1])":   "The argument `list` in the `coll.remove()` function must not be empty.",
		"'a' =~ l[0]":               "Expected Long(1) to be a STRING",
		"l[3][l[1]..1]":             "Expected a numeric value but got: String(\"a\")",
	} {
		if err := runErr(t, graph.New(), values+expression+" AS a"); err.Error() != "cypher: "+want {
			t.Errorf("%s: %v, want %s", expression, err, want)
		}
	}
}
