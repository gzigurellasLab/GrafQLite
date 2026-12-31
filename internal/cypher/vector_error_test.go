package cypher

import (
	"math"
	"strings"
	"testing"
)

// The messages and causes are those of Neo4j 2026.11.
func TestExplainedVectorErrors(t *testing.T) {
	const (
		range4096 = "Function argument to 'vector()' is out of range"
		finite    = "Invalid vector coordinates. The vector coordinates must be finite, but are "
		overflow  = "22N28 The result of the operation 'vector()' has caused an overflow."
	)
	testExplainedErrors(t, []explainedError{
		{"CYPHER 25 RETURN vector([1, 300], 3, INTEGER8)", "arithmetic", "numeric value out of range", "22003", overflow},
		{"CYPHER 25 RETURN vector([1.0 / 0.0], 1, INTEGER)", "arithmetic", "numeric value out of range", "22003", overflow},
		{"CYPHER 25 RETURN vector([1.5, 1e300], 2, FLOAT32)", "argument", "22NBG: " + finite + "[1.5, Infinity].", "22NBG", ""},
		{"CYPHER 25 RETURN vector([0.0 / 0.0], 1, FLOAT)", "argument", "22NBG: " + finite + "[NaN].", "22NBG", ""},
		{"CYPHER 25 RETURN vector('[1e400]', 1, FLOAT)", "argument", "22NBG: " + finite + "[Infinity].", "22NBG", ""},
		{"CYPHER 25 RETURN vector([], 1, FLOAT)", "argument", "22NBE: Invalid vector dimensions. The number of vector dimensions must be between 1 and 4096, but is 0.", "22NBE", ""},
		{"CYPHER 25 RETURN vector([1, 2], 3, INTEGER)", "type", "Expected a VECTOR<INTEGER64>(3), but got VECTOR<INTEGER64>(2)", "22G03", "22N01 Expected the value vector([1, 2], 2, INTEGER64) to be of type VECTOR<INTEGER64>(3), but was of type VECTOR<INTEGER64>(2)."},
		{"CYPHER 25 RETURN vector([1, null], 2, INTEGER)", "type", "Invalid input for function 'vector()': Expected a NUMBER, got: NO_VALUE", "22N38", "22N01"},
		{"CYPHER 25 RETURN vector('[true]', 1, INTEGER)", "type", "Invalid input for function 'vector()': Expected a NUMBER, got: Boolean('true')", "22N38", "22N01"},
		{"CYPHER 25 RETURN vector('[1, a]', 2, INTEGER)", "type", "Invalid input for function 'vector': Expected a NUMBER, got: a", "22N38", "22N01 Expected the value a to be of type INTEGER or FLOAT, but was of type ANY."},
		{"CYPHER 25 UNWIND [0, 1] AS d RETURN vector([1], d, INTEGER)", "argument", range4096, "22N38", "22N03 Expected 'dimension' to be of type INTEGER and in the range 1 to 4096 but found 0."},
		{"CYPHER 25 UNWIND ['a', 1] AS d RETURN vector([1], d, INTEGER)", "type", `Invalid input for function 'vector()': Expected an integer but got String("a")`, "22N38", "22N01"},
		{"CYPHER 25 UNWIND [1, [1]] AS d RETURN vector(d, 1, INTEGER)", "type", "Invalid input for function 'vector()': Expected a string or list but got Long(1)", "22N38", "22N01"},
		{"CYPHER 25 RETURN vector([1], 5000, INTEGER)", "syntax", "Invalid input. '5000' is not a valid value. Must be a number in the range 1 to 4096.", "42001", "42N31 Expected 'dimension' to be NUMBER in the range 1 to 4096 but found 5000."},
		{"CYPHER 25 RETURN vector_norm(vector([1], 1, INTEGER), FOO)", "syntax", "Invalid vector distance metric, expected EUCLIDEAN or MANHATTAN", "42001", "42I62 Unknown distance metric: 'FOO'."},
		{"CYPHER 25 RETURN vector_distance(vector([1], 1, INTEGER), vector([1, 2], 2, INTEGER), DOT)", "argument", "The argument `vector1` and `vector2` in the `vector_distance()` function must be of the same dimension.", "22N38", "22N04"},
		{"CYPHER 25 UNWIND [1, [1]] AS d RETURN vector_distance(d, vector([1], 1, INTEGER), DOT)", "type", "Expected a vector value for `vector_distance`, but got: Long(1).", "22N38", "22N01"},
		{"CYPHER 25 UNWIND [1, [1]] AS d RETURN vector_dimension_count(d)", "type", "Invalid input for function 'vector_dimension_count()': Expected a VECTOR, got: Long(1)", "22N38", "22N01"},
		{"vector.similarity.cosine([1, 2], [1])", "argument", "Invalid input for 'vector.similarity.cosine()': The supplied vectors do not have the same number of dimensions.", "22N38", ""},
		{"vector.similarity.cosine([1], [0])", "argument", "Argument b is not a valid vector for this similarity function.", "22N38", ""},
		{"vector.similarity.euclidean([1e300], [1])", "argument", "Argument a is not a valid vector for this similarity function.", "22N38", ""},
		{"CYPHER 25 UNWIND [1, [1]] AS d RETURN vector.similarity.cosine([1], d)", "type", "Expected argument b to be a LIST<INTEGER | FLOAT>", "22N38", "22N01"},
	})
}

// A vector as text is a list in Cypher. The place of an error is in that text.
func TestVectorsFromText(t *testing.T) {
	for text, want := range map[string]string{
		"[- 1, (2), 1_0, /* a */ 3]": "vector([-1, 2, 10, 3], 4, INTEGER64)",
		"[1, 2]x":                    "Invalid input 'x' (line 1, column 7 (offset: 6))",
		"[1,,2]":                     "Invalid input ',': expected an expression (line 1, column 4 (offset: 3))",
		"[1 2]":                      "Invalid input '2': expected an expression, ',' or ']' (line 1, column 4 (offset: 3))",
		"[1,":                        "Invalid input '': expected an expression (line 1, column 4 (offset: 3))",
	} {
		source := "CYPHER 25 RETURN toString(vector('" + text + "', 4, INTEGER)) AS x"
		result, err := Exec(fixture(t), mustParse(t, source))
		if err == nil {
			if got := result.Rows[0][0]; got != want {
				t.Errorf("%s: %v, want %s", text, got, want)
			}
			continue
		}
		at, _ := ErrorPlace(err, source)
		if got := err.Error() + at; !strings.HasPrefix(got, "cypher: "+want+"\n\""+text+"\"") {
			t.Errorf("%s: error %q, want %q", text, got, want)
		}
	}
}

// Coordinates that do not fit 32 bits are infinite for these functions.
func TestVectorFunctionsWithExtremeCoordinates(t *testing.T) {
	const huge, one = "vector([1e300], 1, FLOAT)", "vector([1], 1, FLOAT)"
	for expression, want := range map[string]float64{
		"vector_norm(" + huge + ", EUCLIDEAN)":                        math.Inf(1),
		"vector_distance(" + huge + ", " + one + ", DOT)":             math.Inf(-1),
		"vector_distance(" + huge + ", " + one + ", HAMMING)":         1,
		"vector_distance(" + huge + ", " + huge + ", MANHATTAN)":      math.NaN(),
		"vector_distance(vector([0], 1, FLOAT), " + one + ", COSINE)": math.NaN(),
		"toFloat(vector_dimension_count(" + huge + "))":               1,
	} {
		got := run(t, fixture(t), "CYPHER 25 RETURN "+expression+" AS x").Rows[0][0].(float64)
		if got != want && !(math.IsNaN(got) && math.IsNaN(want)) {
			t.Errorf("%s = %v, want %v", expression, got, want)
		}
	}
}
