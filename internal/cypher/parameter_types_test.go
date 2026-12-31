package cypher

import (
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The type of a parameter is checked before the query runs, except for null, a
// FLOAT and bytes.
func TestParameterTypes(t *testing.T) {
	g := fixture(t)
	const syntax, typed = "SyntaxError ", "TypeError "
	const properties = "expected Map, Node, Relationship, Point, Duration, Date, Time, LocalTime, LocalDateTime or DateTime but was "
	for _, test := range []struct {
		query string
		value any
		want  string // empty if the query is valid
	}{
		{"MATCH (n:Missing) WHERE $p RETURN n", int64(1), syntax + "Type mismatch for parameter 'p': expected Boolean but was Integer"},
		{"MATCH (n:Missing) WHERE $p RETURN n", true, ""},
		{"RETURN $p AND true", "a", syntax + "Type mismatch for parameter 'p': expected Boolean but was String"},
		{"RETURN $p AND $p", 1.5, typed + "Don't know how to treat that as a predicate: Double(1.500000e+00)"},
		{"RETURN NOT $p", []any{int64(1)}, ""},
		{"RETURN $p =~ 'a'", int64(1), syntax + "Type mismatch for parameter 'p': expected String but was Integer"},
		{"RETURN all(x IN $p WHERE x > 0)", int64(1), syntax + "Type mismatch for parameter 'p': expected List<T> but was Integer"},
		{"RETURN size($p)", int64(1), syntax + "Type mismatch for parameter 'p': expected String, Vector or List<T> but was Integer"},
		{"RETURN size($p)", 1.5, typed + "Invalid input for function 'size()'"},
		{"RETURN size($p)", nil, ""},
		{"RETURN -$p", map[string]any{}, syntax + "Type mismatch for parameter 'p': expected Float or Integer but was Map, Node or Relationship"},
		{"RETURN $p + $p", true, syntax + "Type mismatch for parameter 'p': expected String or List<T> but was Boolean (line 1, column 23 (offset: 22))"},
		{"RETURN true + true", nil, syntax + "Type mismatch: expected String or List<T> but was Boolean (line 1, column 25 (offset: 24))"},
		{"RETURN $p || $p", 1.5, typed + "Cannot concatenate `Double` and `Double`"},
		{"RETURN $p.a", []any{}, syntax + "Type mismatch for parameter 'p': " + properties + "List<T>"},
		{"RETURN $p['a']", "a", syntax + "Type mismatch for parameter 'p': " + properties + "String"},
		{"RETURN $p['a']", map[string]any{"a": int64(1)}, ""},
		{"RETURN $p['a']", graph.ByteArray{1}, typed},
		{"RETURN 1['a']", nil, syntax + "Type mismatch: expected Map, Node or Relationship but was Integer"},
		{"RETURN $p[0]", map[string]any{}, syntax + "Type mismatch: map key must be given as String, but was Integer"},
		{"CREATE (:P $p)", int64(1), syntax + "Type mismatch for parameter 'p': expected Map, Node or Relationship but was Integer (line 1, column 22 (offset: 21))"},
		{"CREATE (:P)-[:R $p]->(:P)", "a", syntax + "Type mismatch for parameter 'p': expected Map, Node or Relationship but was String"},
		{"CREATE (:P $p)", 1.5, typed + "Parameter provided for node creation is not a Map, instead got 1.5"},
		{"CREATE (:P $p)", nil, typed + "Parameter provided for node creation is not a Map, instead got NO_VALUE"},
		{"RETURN 1 LIMIT $p", TimeValue{}, syntax + "Type mismatch for parameter 'p': expected Integer but was Time"},
		{"RETURN toUpper($p)", math.NaN(), typed},
		{"RETURN -$p", []any{"a"}, syntax + "Type mismatch for parameter 'p': expected Float or Integer but was List<String>"},
		{"UNWIND $p AS x RETURN x AND true", []any{"a", "b"}, syntax + "Type mismatch: expected Boolean but was String (line 1, column 33 (offset: 32))"},
		{"UNWIND $p AS x CREATE (:P {a: x.a})", []any{"a"}, syntax + "Type mismatch: " + properties + "String"},
		{"UNWIND $p AS x RETURN x.a", []any{"a", int64(1)}, typed},
		{"UNWIND $p AS x RETURN x.a", []any{}, ""},
		{"MATCH (n) SET n[$p] = 1", map[string]any{}, syntax + "Type mismatch for parameter 'p': node or relationship property key must be given as String, but was Map, Node or Relationship"},
		{"MATCH (n) REMOVE n[$p]", int64(1), syntax + "Type mismatch for parameter 'p': node or relationship property key must be given as String, but was Integer"},
		{"RETURN 'a'[$p]", true, syntax + "Type mismatch: expected Map, Node or Relationship but was String"},
		{"RETURN $p[$p]", true, syntax + "Type mismatch for parameter 'p': expected Map, Node, Relationship or List<T> but was Boolean"},
		{"RETURN $p.a[$p]", map[string]any{"a": int64(1)}, typed + "`Long(1)` is not a collection or a map."},
		{"RETURN [1][$p]", "a", syntax + "Type mismatch for parameter 'p': list index must be given as Integer, but was String"},
	} {
		_, err := ExecParams(g, mustParse(t, "CYPHER 25 "+test.query), Params{"p": test.value})
		var syntaxErr *SyntaxError
		var typeErr *TypeError
		got := ""
		switch {
		case errors.As(err, &syntaxErr):
			got = syntax
		case errors.As(err, &typeErr):
			got = typed
		}
		if err != nil {
			place, _ := ErrorPlace(err, "CYPHER 25 "+test.query)
			got += strings.TrimPrefix(err.Error(), "cypher: ") + place
		}
		if test.want == "" && err != nil || !strings.HasPrefix(got, test.want) {
			t.Errorf("%s with %v: %q, want %q", test.query, test.value, got, test.want)
		}
	}
}
