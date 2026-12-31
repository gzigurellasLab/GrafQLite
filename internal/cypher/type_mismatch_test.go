package cypher

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// The errors were observed on Neo4j 5.26.31 and 2026.11.
func TestErrorsOfTypesSayWhichValueIsWrong(t *testing.T) {
	const (
		operand  = "42001 22NB1"
		place    = "22G03 22N27"
		coercion = "Coercion of list to boolean is not allowed. Please use `NOT isEmpty(...)` instead."
		property = "Boolean, Float, Integer, Number, Point, String, Duration, Date, Time, LocalTime, LocalDateTime, DateTime, List<Boolean>, List<Float>, List<Integer>, List<Number>, List<Point>, List<String>, List<Duration>, List<Date>, List<Time>, List<LocalTime>, List<LocalDateTime> or List<DateTime>"
		owner    = "Type mismatch: expected Map, Node, Relationship, Point, Duration, Date, Time, LocalTime, LocalDateTime or DateTime but was "
	)
	for _, tc := range []struct {
		query, message string
		offset         int
		codes, status  string
	}{
		{"RETURN toUpper(1)", "Type mismatch: expected String but was Integer", 15, place, "Invalid input 'Integer' for argument at index 0 of function toUpper(). Expected to be String."},
		{"RETURN substring('abc', 'a')", "Type mismatch: expected Integer but was String", 24, place, "Invalid input 'String' for argument at index 1 of function substring(). Expected to be Integer."},
		{"RETURN sum('a')", "Type mismatch: expected Float, Integer or Duration but was String", 11, place, "of function sum(). Expected to be Float, Integer or Duration."},
		{"RETURN head(1)", "Type mismatch: expected List<T> but was Integer", 12, operand, "expected to be List<T> but was 'Integer'."},
		{"RETURN toUpper((1 + 2))", "Type mismatch: expected String but was Integer", 18, place, ""},
		{"RETURN toUpper([1][0])", "Type mismatch: expected String but was Integer", 19, place, ""},
		{"RETURN toUpper(NOT true)", "Type mismatch: expected String but was Boolean", 15, place, ""},
		{"RETURN toUpper(1 < 2 < 3)", "Type mismatch: expected String but was Boolean", 17, place, ""},
		{"RETURN toUpper(1 IS NULL)", "Type mismatch: expected String but was Boolean", 17, place, ""},
		{"RETURN 1 + 2 + true", "Type mismatch: expected Float, Integer, String or List<T> but was Boolean", 15, operand, "expected to be Float, Integer, String or List<T> but was 'Boolean'."},
		{"RETURN 2 ^ 'a'", "Type mismatch: expected Float but was String", 11, operand, ""},
		{"RETURN 1, NOT true, NOT 1", "Type mismatch: expected Boolean but was Integer", 24, operand, ""},
		{"MATCH (n) RETURN n, NOT n", "Type mismatch: expected Boolean but was Node", 24, operand, ""},
		{"WITH 1 AS x RETURN x + 1, 1 IN x", "Type mismatch: expected List<T> but was Integer", 31, place, "Invalid input 'Integer' for `x`. Expected to be List<T>."},
		{"RETURN [1][true]", "Type mismatch: list index must be given as Integer, but was Boolean", 11, place, "Invalid input 'Boolean' for list index. Expected to be Integer."},
		{"RETURN {a: 1}[1]", "Type mismatch: map key must be given as String, but was Integer", 14, place, "Invalid input 'Integer' for map key. Expected to be String."},
		{"MATCH (n) RETURN n[1]", "Type mismatch: node or relationship property key must be given as String, but was Integer", 19, place, ""},
		{"RETURN 1[0]", "Type mismatch: expected List<T> but was Integer", 7, operand, ""},
		{"RETURN 1.a", owner + "Integer", 7, operand, ""},
		{"MATCH p = (n)-->() RETURN p.a", owner + "Path", 26, place, "Invalid input 'Path' for `p`."},
		{"MATCH (n) WHERE n RETURN n", "Type mismatch: expected Boolean but was Node", 16, place, "Invalid input 'Node' for `n`. Expected to be Boolean."},
		{"WITH 1 AS x WITH x WHERE x RETURN x", "Type mismatch: expected Boolean but was Integer", 25, place, ""},
		{"MATCH (n) SET n.a.b = 1", "Type mismatch: expected Node or Relationship but was " + property, 14, operand, ""},
		{"WITH 1 AS x RETURN x{.a}", "Type mismatch: expected Map, Node or Relationship but was Integer", 19, place, ""},
		{"MATCH (n) WHERE NOT [1] RETURN n", coercion, 20, "42001 22N37", "Cannot coerce LIST to BOOLEAN."},
		{"RETURN reduce(a = 0, x IN [1] | 'a')", "Type mismatch: accumulator is Integer but expression has type String", 32, place, "Invalid input 'String' for accumulator. Expected to be Integer."},
		{"MATCH (n) SET n = 1", "Type mismatch: expected Map, Node or Relationship but was Integer", 18, operand, ""},
		{"MATCH (n) SET n[1] = 1", "Type mismatch: node or relationship property key must be given as String, but was Integer", 16, place, ""},
		{"WITH 1 AS n SET n.a = 1", owner + "Integer", 16, place, "Invalid input 'Integer' for `n`."},
		{"WITH 1 AS x REMOVE x:A", "Type mismatch: expected Node but was Integer", 19, place, ""},
		{"WITH 1 AS n DELETE n", "Type mismatch: expected Node, Path or Relationship but was Integer", 19, place, ""},
		{"CALL db.awaitIndexes('a')", "Type mismatch: expected Integer but was String", 21, operand, ""},
		{"LOAD CSV FROM 1 AS l RETURN l", "Type mismatch: expected String but was Integer", 14, operand, ""},
		{"RETURN EXISTS { MATCH (n) WHERE 1 RETURN n }", "Type mismatch: expected Boolean but was Integer", 32, operand, ""},
		{"CYPHER 25 RETURN toUpper([1][0])", "Type mismatch: expected String but was Integer", 28, place, "Invalid input 'INTEGER' for argument at index 0 of function toUpper(). Expected to be STRING."},
		{"CYPHER 25 RETURN 1 IN 2", "Type mismatch: expected List<T> but was Integer", 22, operand, "expected to be LIST but was 'INTEGER'."},
		{"CYPHER 25 RETURN [1].a", owner + "List<Integer>", 17, operand, "DATE, ZONED TIME, LOCAL TIME, LOCAL DATETIME or ZONED DATETIME but was 'LIST<INTEGER>'."},
	} {
		query, err := Parse(tc.query)
		if err == nil {
			err = AnalyzeQuery(query)
		}
		if err == nil || err.Error() != "cypher: "+tc.message {
			t.Errorf("%s: %v, want %s", tc.query, err, tc.message)
			continue
		}
		if text, _ := ErrorPlace(err, tc.query); !strings.Contains(text, fmt.Sprintf("(offset: %d))", tc.offset)) {
			t.Errorf("%s: place %q, want the offset %d", tc.query, text, tc.offset)
		}
		status := gqlstatus.Of(err)
		if status == nil || status.Cause == nil || status.Code+" "+status.Cause.Code != tc.codes || !strings.Contains(status.Cause.Description(), tc.status) {
			t.Errorf("%s: status %+v, want %s with %s", tc.query, status, tc.codes, tc.status)
		}
	}
}

// Cypher 25 checks the argument of reverse() only when the query runs.
func TestReverseOfAnotherType(t *testing.T) {
	g := fixture(t)
	for version, want := range map[string]string{
		"CYPHER 5 ":  "Type mismatch: expected String or List<T> but was Integer",
		"CYPHER 25 ": "Invalid input for function 'reverse()': Expected a string or a list",
	} {
		err := runErr(t, g, version+"RETURN reverse(1)")
		var typeErr *TypeError
		if !strings.Contains(err.Error(), want) || errors.As(err, &typeErr) != (version == "CYPHER 25 ") {
			t.Errorf("%s: %T %v, want %s", version, err, err, want)
		}
	}
	if rows := run(t, g, "CYPHER 25 MATCH (n) RETURN reverse(1) LIMIT 0").Rows; len(rows) != 0 {
		t.Errorf("no row was asked for, but there are %d", len(rows))
	}
}
