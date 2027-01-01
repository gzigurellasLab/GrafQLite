package cypher

import (
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestAllReduceTakesOtherTypes(t *testing.T) {
	g := graph.New()
	for query, want := range map[string][][]any{
		`RETURN allReduce(acc = 0, x IN [1.5, 2] | acc + x, acc < 6.05)`:                      {{true}},
		`RETURN allReduce(acc = 0, x IN [1.5, 2] | acc + x, acc < 3)`:                         {{false}},
		`WITH [1, 2.5] AS l RETURN allReduce(acc = 0, x IN l | acc + x, acc % 1 IN [0, 0.5])`: {{true}},
		`UNWIND ['a', 1] AS y RETURN allReduce(acc = 0, x IN [1, 2] | acc + y, true)`:         {{true}, {true}},
		`UNWIND ['a', 1] AS y RETURN allReduce(acc = 0, x IN [1, 2] | acc + y, acc < 5)`:      {{nil}, {true}},
		`UNWIND ['a', 1] AS y RETURN allReduce(acc = y, x IN [1] | x, acc = 1)`:               {{true}, {true}},
	} {
		if got := run(t, g, "CYPHER 25 "+query).Rows; !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %v, want %v", query, got, want)
		}
	}
	testExplainedErrors(t, []explainedError{
		{"CYPHER 25 RETURN allReduce(acc = 0, x IN [1] | 'b', true)", "syntax", "Type mismatch: accumulator is Integer but reduction has type String", "22G03", "22N27 "},
		{"CYPHER 25 RETURN allReduce(acc = 0, x IN [1, 2] | {a: x}, acc.a > 0)", "syntax", "Type mismatch: accumulator is Integer but reduction has type Map", "22G03", "22N27 "},
		{"CYPHER 25 RETURN allReduce(acc = 0, x IN [1.5] | acc + x, true)", "syntax", "Type mismatch: accumulator is Integer but reduction has type Float", "22G03", "22N27 "},
		{"CYPHER 25 RETURN allReduce(acc = [], x IN [1, 2] | x, true)", "syntax", "Type mismatch: accumulator is List<T> but reduction has type Integer", "22G03", "22N27 "},
	})
}
