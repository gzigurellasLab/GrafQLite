package cypher

import (
	"reflect"
	"testing"
)

func TestWrongOperandsAreExplained(t *testing.T) {
	const arithmetic, typed, byZero = "arithmetic", "type", "22N28 The result of the operation '/ by zero' has caused an overflow."
	overflow := func(operator string) string {
		return "22N28 The result of the operation '" + operator + "' has caused an overflow."
	}
	wrong := func(value, expected, actual string) string {
		return "22N01 Expected the value " + value + " to be of type " + expected + ", but was of type " + actual + " NOT NULL."
	}
	predicate := "Don't know how to treat that as a predicate: Long(1)"
	notBoolean := wrong("1", "BOOLEAN", "INTEGER")
	// The operands come from a list, so that their types are known only when
	// the query runs.
	testExplainedErrors(t, []explainedError{
		{"9223372036854775807 + 1", arithmetic, "long overflow", "22003", overflow("+")},
		{"-9223372036854775808 - 1", arithmetic, "long overflow", "22003", overflow("-")},
		{"9223372036854775807 * 2", arithmetic, "long overflow", "22003", overflow("*")},
		{"head([-9223372036854775808, 1]) / -1", arithmetic, "long overflow", "22003", overflow("/")},
		{"-head([-9223372036854775808, 1])", arithmetic, "long overflow", "22003", overflow("-")},
		{"abs(head([-9223372036854775808, 1]))", arithmetic, "numeric value out of range", "22003", overflow("abs()")},
		{"1 / 0", arithmetic, "/ by zero", "22012", byZero},
		{"1 % 0", arithmetic, "/ by zero", "22012", byZero},
		{"duration('P1D') / 0", arithmetic, "/ by zero", "22012", byZero},
		{"head(['a', 1]) - 1", typed, "Cannot subtract `Long` from `String`", "22G03", wrong("'a'", "FLOAT, INTEGER or DURATION", "STRING")},
		{"1 - head(['a', 1])", typed, "Cannot subtract `String` from `Long`", "22G03", wrong("'a'", "FLOAT or INTEGER", "STRING")},
		{"-head(['a', 1])", typed, "Cannot subtract `String` from `Long`", "22G03", wrong("'a'", "FLOAT or INTEGER", "STRING")},
		{"head(['a', 1]) * 1.5", typed, "Cannot multiply `String` and `Double`", "22G03", wrong("'a'", "FLOAT, INTEGER or DURATION", "STRING")},
		{"head([true, 1]) / 2", typed, "Cannot divide `Boolean` by `Long`", "22G03", wrong("true", "FLOAT, INTEGER or DURATION", "BOOLEAN")},
		{"2 / head([duration('P1D'), 1])", typed, "Cannot divide `Long` by `Duration`", "22G03", wrong("P1D", "FLOAT or INTEGER", "DURATION")},
		{"head(['a', 1]) % 2", typed, "Cannot calculate modulus of `String` and `Long`", "22G03", wrong("'a'", "FLOAT or INTEGER", "STRING")},
		{"head(['a', 1]) ^ 2", typed, "Cannot raise `String` to the power of `Long`", "22G03", wrong("'a'", "FLOAT or INTEGER", "STRING")},
		{"1 + head([true, 1])", typed, "Cannot add `Long` and `Boolean`", "22G03", wrong("true", "FLOAT, INTEGER, STRING or LIST", "BOOLEAN")},
		{"head([date('2020-01-01'), 1]) + 1", typed, "Cannot add `Date` and `Long`", "22G03", wrong("1", "STRING, DURATION or LIST", "INTEGER")},
		{"head([{a: 1}, 1]) + 'a'", typed, "Cannot add `Map` and `String`", "22G03", wrong("'a'", "MAP or LIST", "STRING")},
		{"head([1, 'a']) || 'a'", typed, "Cannot concatenate `Long` and `String`", "22G03", wrong("1", "STRING or LIST", "INTEGER")},
		{"'a' || head([1, 'a'])", typed, "Cannot concatenate `String` and `Long`", "22G03", wrong("1", "STRING", "INTEGER")},
		{"NOT head([1, true])", typed, predicate, "22G03", notBoolean},
		{"head([1, true]) XOR true", typed, predicate, "22G03", notBoolean},
		{"null AND head([1, true])", typed, predicate, "22G03", notBoolean},
		{"CASE WHEN head([1, true]) THEN 1 END", typed, predicate, "22G03", notBoolean},
		{"[x IN [1, true] WHERE x]", typed, predicate, "22G03", notBoolean},
		{"head([1, [1]])[0]", typed, "`Long(1)` is not a collection or a map. Element access is only possible by performing a collection lookup using an integer index, " +
			"or by performing a map lookup using a string key (found: Long(1)[Long(0)])", "22G03", wrong("1", "LIST or MAP", "INTEGER")},
		{"head([[1], 1])['foo']", typed, "Type mismatch: expected a map but was List{Long(1)}", "22G03", wrong("List{Long(1)}", "MAP", "LIST<INTEGER NOT NULL>")},
		{"[1, 2][head([1.5, 1])]", typed, "Cannot access a list using an non-integer number index, got Double(1.500000e+00)", "22G03", wrong("1.5", "INTEGER", "FLOAT")},
		{"head([1, {}]).foo", typed, "Type mismatch: expected a map but was Long(1)", "22G03", wrong("1", "MAP", "INTEGER")},
		{"head(['a', {}])['foo']", typed, `Type mismatch: expected a map but was String("a")`, "22G03", wrong("'a'", "MAP", "STRING")},
		{"{a: 1}[head([1, 'a'])]", typed, "Cannot access a map 'Map{a -> Long(1)}' by key 'Long(1)'", "22G03", wrong("1", "STRING", "INTEGER")},
		{"[1, 2][head(['a', 1])..]", typed, `Expected a numeric value but got: String("a")`, "22G03", wrong("'a'", "INTEGER or FLOAT", "STRING")},
	})
}

func TestBoundsOfASliceCanBeFloats(t *testing.T) {
	g := fixture(t)
	for expression, want := range map[string][]any{
		"[1, 2, 3][..head([1.9, 1])]":           {int64(1)},
		"[1, 2, 3][head([-1.5, 1])..]":          {int64(3)},
		"[1, 2, 3][head([0.0 / 0.0, 1])..]":     {int64(1), int64(2), int64(3)},
		"[1, 2, 3][..head([1e300, 1])]":         {int64(1), int64(2), int64(3)},
		"[1, 2, 3][..head([1.0 / 0, 1])]":       {int64(1), int64(2), int64(3)},
		"[1, 2, 3][-9223372036854775808..]":     {int64(1), int64(2), int64(3)},
		"[1, 2, 3][..head([4294967297, 1])]":    {int64(1), int64(2), int64(3)},
		"[1, 2, 3][head([-4294967296, 1])..-1]": {int64(1), int64(2)},
	} {
		if got := run(t, g, "RETURN "+expression).Rows[0][0]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %v, want %v", expression, got, want)
		}
	}
}

// Neo4j leaves out a literal that cannot change the result.
func TestValuesBesideABooleanLiteral(t *testing.T) {
	g := fixture(t)
	for expression, want := range map[string]any{
		"x AND true": int64(1), "true AND x": int64(1), "x OR false": int64(1), "false OR x": int64(1),
		"x AND false": false, "false AND x": false, "x OR true": true, "true OR x": true,
	} {
		if got := run(t, g, "UNWIND [1, 'a'] AS x RETURN "+expression).Rows[0][0]; got != want {
			t.Errorf("%s = %v, want %v", expression, got, want)
		}
	}
}
