package cypher

import (
	"reflect"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

func TestWrongArgumentsAreExplained(t *testing.T) {
	const typed, argument = "type", "argument"
	wrong := func(value, expected, actual string) string {
		return "22N01 Expected the value " + value + " to be of type " + expected + ", but was of type " + actual + " NOT NULL."
	}
	needsText := func(function string) string {
		return "Expected a string value for `" + function + "`, but got: Long(1); consider converting it to a string with toString()."
	}
	input := func(function string) string { return "Invalid input for function '" + function + "()': Expected " }
	notText := wrong("1", "STRING", "INTEGER")
	const one, text = "head([1, 'a'])", "head(['a', 1])"
	// The arguments come from a list, so that their types are known only when
	// the query runs.
	testExplainedErrors(t, []explainedError{
		{"toUpper(" + one + ")", typed, needsText("toUpper"), "22N38", notText},
		{"lower(" + one + ")", typed, needsText("toLower"), "22N38", notText},
		{"rtrim(" + one + ")", typed, needsText("rtrim"), "22N38", notText},
		{"btrim('abc', " + one + ")", typed, needsText("btrim"), "22N38", notText},
		{"substring(" + one + ", 1)", typed, needsText("substring"), "22N38", notText},
		{"left(" + one + ", 1)", typed, needsText("left"), "22N38", notText},
		{"split(" + one + ", 'a')", typed, needsText("split"), "22N38", notText},
		{"replace(" + one + ", 'a', 'b')", typed, needsText("replace"), "22N38", notText},
		{"normalize(" + one + ")", typed, needsText("normalize"), "22N38", notText},
		{"char_length(" + one + ")", typed, input("character_length") + "a String, got: Long(1)", "22N38", notText},
		{"abs(" + text + ")", typed, "abs() requires numbers", "22N38", wrong(`"a"`, "INTEGER or FLOAT", "STRING")},
		{"round(" + text + ")", typed, "round() requires numbers", "22N38", wrong(`"a"`, "INTEGER or FLOAT", "STRING")},
		{"atan2(1, " + text + ")", typed, "atan2() requires numbers", "22N38", wrong(`"a"`, "INTEGER or FLOAT", "STRING")},
		{"left('abc', " + text + ")", typed, `Invalid input for length value in function 'left()': Expected a numeric value but got: String("a")`, "22N38", wrong(`"a"`, "INTEGER or FLOAT", "STRING")},
		{"substring('abc', " + text + ")", typed, `Invalid input for start value in function 'substring()': Expected a numeric value but got: String("a")`, "22N38", wrong(`"a"`, "INTEGER or FLOAT", "STRING")},
		{"CYPHER 25 RETURN replace('abc', 'a', 'b', " + text + ")", typed, `Invalid input for limit value in function 'replace()': Expected an integer value but got: String("a")`, "22N38", wrong(`"a"`, "INTEGER", "STRING")},
		{"left('abc', -1)", argument, "Function argument to 'left()' is out of range", "22N38", "22N03 Expected 'length' to be of type INTEGER and in the range 0 to 2147483647 but found -1."},
		{"substring('abc', -1)", argument, "Function argument to 'substring()' is out of range", "22N38", "22N03 Expected 'start' to be of type INTEGER and in the range 0 to 2147483647 but found -1."},
		{"CYPHER 25 RETURN replace('abc', 'a', 'b', -1)", argument, "Function argument to 'replace()' is out of range", "22N38", "22N03 Expected 'limit' to be of type INTEGER and in the range 0 to 9223372036854775807 but found -1."},
		{"range(1, 10, 0)", argument, "Step argument to 'range()' cannot be zero", "22N38", "22N03 Expected 'step' to be of type INTEGER and in the range 1 to 9223372036854775807 but found 0."},
		{"range(1, null)", typed, "Invalid input for end value in function 'range()': Expected a numeric value but got: NO_VALUE", "22N38", "22N01 Expected the value <null> to be of type INTEGER or FLOAT, but was of type NULL."},
		{"round(1.55, 1, 'foo')", argument, "Unknown rounding mode. Valid values are: CEILING, FLOOR, UP, DOWN, HALF_EVEN, HALF_UP, HALF_DOWN.", "22000", "22N26 "},
		{"CYPHER 25 WITH ['a', -1] AS l RETURN round(l[0], l[0], 'foo')", argument, "Unknown rounding mode.", "22000", "22N26 "},
		{"CYPHER 25 WITH ['a', -1] AS l RETURN round(l[0], 1, l[1])", typed, "Expected a string value for `round`, but got: Long(-1).", "22N38", "22N01 "},
		{"CYPHER 25 WITH ['a', -1] AS l RETURN substring('abc', -1, l[0])", typed, "Invalid input for length value in function 'substring()'", "22N38", "22N01 "},
		{"CYPHER 25 WITH ['a', -1] AS l RETURN vector(l[1], l[1], INTEGER)", typed, "Invalid input for function 'vector()': Expected a string or list but got Long(-1)", "22N38", "22N01 "},
		{"size(" + one + ")", typed, input("size") + "a String, Vector or List, got: Long(1)", "22N38", wrong("1", "STRING, VECTOR or LIST<ANY>", "INTEGER")},
		{"isEmpty(" + one + ")", typed, input("isEmpty") + "a List, Map, or String, got: Long(1)", "22N38", wrong("1", "LIST<ANY>, MAP or STRING", "INTEGER")},
		{"reverse(" + one + ")", typed, input("reverse") + "a string or a list; consider converting the value to a string with toString() or creating a list.", "22N38", wrong("1", "STRING or LIST<ANY>", "INTEGER")},
		{"head(" + one + ")", typed, input("head") + "Long(1) to be a list", "22N38", wrong("1", "LIST<ANY>", "INTEGER")},
		{"toIntegerList(" + one + ")", typed, input("toIntegerList") + "a List or Vector, got: Long(1)", "22N38", wrong("1", "LIST<ANY> or VECTOR", "INTEGER")},
		{"keys(" + one + ")", typed, input("keys") + "a node, a relationship or a literal map but got Long(1)", "22N38", wrong("1", "NODE, RELATIONSHIP or LITERAL MAP", "INTEGER")},
		{"id(" + one + ")", typed, input("id") + "Long(1) to be a node or relationship, but it was `Long`", "22N38", wrong("1", "NODE or RELATIONSHIP", "INTEGER")},
		{"type(" + one + ")", typed, input("type") + "a Relationship, got: Long(1)", "22N38", wrong("1", "RELATIONSHIP", "INTEGER")},
		{"labels(" + one + ")", typed, input("labels") + "a Node, got: Long(1)", "22N38", wrong("1", "NODE", "INTEGER")},
		{"nodes(" + one + ")", typed, input("nodes") + "Long(1) to be a path", "22N38", wrong("1", "PATH", "INTEGER")},
		{"length(" + one + ")", typed, input("length") + "a Path, got: Long(1)", "22N38", wrong("1", "PATH", "INTEGER")},
		{"startNode(" + one + ")", typed, input("startNode") + "Long(1) to be a RelationshipValue", "22N38", wrong("1", "RELATIONSHIP", "INTEGER")},
		{"toInteger(head([[1], '1']))", typed, input("toInteger") + "a String, Float, Integer or Boolean, got: List{Long(1)}", "22N38", wrong("[1]", "STRING, FLOAT, INTEGER or BOOLEAN", "LIST<INTEGER NOT NULL>")},
		{"trim(" + one + " FROM 'abc')", typed, needsText("btrim"), "22N38", notText},
		{"round(1.5, 1, " + one + ")", typed, "Expected a string value for `round`, but got: Long(1).", "22N38", notText},
		{"COLLECT { MATCH p = (a {name: 'Alice'})-->({name: 'Bob'}) UNWIND [p, 1] AS x RETURN toInteger(x) }", typed, input("toInteger") + "a String, Float, Integer or Boolean, got: Path{(0)-[0]-(1)}", "22N38", wrong("(id=0)-[id=0]->(id=1)", "STRING, FLOAT, INTEGER or BOOLEAN", "PATH")},
		{"toFloat(head([true, '1']))", typed, input("toFloat") + "a String, Float or Integer, got: Boolean('true')", "22N38", wrong("true", "STRING, FLOAT or INTEGER", "BOOLEAN")},
		{"toBoolean(head([1.5, '1']))", typed, input("toBoolean") + "a Boolean, Integer or String, got: Double(1.500000e+00)", "22N38", wrong("1.5", "BOOLEAN, INTEGER or STRING", "FLOAT")},
		{"toInteger('9223372036854775808')", typed, "integer, 9223372036854775808, is too large", "22003", "22N03 Expected 'input' to be of type INTEGER and in the range -9223372036854775808 to 9223372036854775807 but found 9223372036854775808."},
	})
}

func TestUnknownNormalFormIsExplained(t *testing.T) {
	_, err := Parse("RETURN normalize('a', foo)")
	if want := "cypher: Invalid normal form, expected NFC, NFD, NFKC, NFKD"; err == nil || !strings.HasPrefix(err.Error(), want) {
		t.Errorf("error %v, want %q", err, want)
	}
	if status := gqlstatus.Of(err); status == nil || status.Cause == nil || status.Cause.Code != "42N49" {
		t.Errorf("status %v, want the cause 42N49", status)
	}
}

func TestNumbersOfArgumentsCanBeFloats(t *testing.T) {
	g := fixture(t)
	for expression, want := range map[string]any{
		"substring('abc', x)":    "bc",
		"substring('abc', 0, x)": "a",
		"left('abc', x)":         "a",
		"right('abc', x)":        "c",
		"range(x, 2)":            []any{int64(1), int64(2)},
		"range(1, x)":            []any{int64(1)},
		"range(1, 2, x)":         []any{int64(1), int64(2)},
	} {
		if got := run(t, g, "UNWIND [1.9, 1] AS x RETURN "+expression).Rows[0][0]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %#v, want %#v", expression, got, want)
		}
	}
	if got := run(t, g, "CYPHER 25 RETURN string.join(['a', null, 'b'], '-')").Rows[0][0]; got != "a-b" {
		t.Errorf("string.join() with a null = %#v, want a-b", got)
	}
}
