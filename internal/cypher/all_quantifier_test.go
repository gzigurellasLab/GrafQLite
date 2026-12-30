package cypher

import (
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestAllQuantifierInFunctionCalls(t *testing.T) {
	for expression, want := range map[string]any{
		"count(ALL x)":                           int64(3),
		"count(ALL (x))":                         int64(3),
		"count(ALL [x])":                         int64(3),
		"sum(all x + 1)":                         int64(7),
		"collect(ALL x)":                         []any{int64(1), int64(1), int64(2)},
		"percentileCont(ALL x, 0.5)":             int64(1),
		"collect(all(y IN [1] WHERE y = x))":     []any{true, true, false},
		"collect(ALL all(y IN [1] WHERE y = x))": []any{true, true, false},
		"collect(toString(ALL x))":               []any{"1", "1", "2"},
	} {
		result, err := Exec(graph.New(), mustParse(t, "UNWIND [1, 1, 2] AS x RETURN "+expression))
		if err != nil {
			t.Errorf("%s: %v", expression, err)
		} else if got := result.Rows[0][0]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %#v, want %#v", expression, got, want)
		}
	}
	for _, expression := range []string{"count(ALL *)", "count(ALL DISTINCT 1)"} {
		query, err := Parse("RETURN " + expression)
		if err == nil {
			_, err = Exec(graph.New(), query)
		}
		if err == nil {
			t.Errorf("%s: want an error", expression)
		}
	}
}
