package cypher

import (
	"errors"
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestProcedureArgumentsAreCoerced(t *testing.T) {
	RegisterFn(&Procedure{Name: "test.show", Args: []ProcParam{{Name: "whole", Type: "INTEGER"}, {Name: "text", Type: "STRING?", Optional: true}},
		Outs: []ProcOut{{Name: "value", Type: "INTEGER"}},
		Fn:   func(_ *Tx, args []any) ([][]any, error) { return [][]any{{args[0]}}, nil }})
	t.Cleanup(ResetProcedures)
	g := graph.New()
	for query, want := range map[string]any{
		"UNWIND [5.9] AS x CALL test.show(x) YIELD value RETURN value":                  int64(5),
		"UNWIND [5.9] AS x WITH x CALL test.show(x) YIELD value RETURN value":           int64(5),
		"WITH [-5.9] AS l CALL test.show(l[0]) YIELD value RETURN value":                int64(-5),
		"UNWIND [{a: 5.0}] AS x CALL test.show(x.a) YIELD value RETURN value":           int64(5),
		"CYPHER 25 UNWIND [{a: 5.5}] AS x CALL test.show(x.a) YIELD value RETURN value": int64(5),
		"UNWIND [5.9] AS x WITH max(x) AS y CALL test.show(y) YIELD value RETURN value": int64(5),
		"CALL test.show(coalesce(null, 5.9))":                                           int64(5),
		"UNWIND [null] AS x CALL test.show(x) YIELD value RETURN value":                 nil,
	} {
		if got := run(t, g, query).Rows[0][0]; got != want {
			t.Errorf("%s: %T %v, want %v", query, got, got, want)
		}
	}
	for query, want := range map[string]string{
		"UNWIND [{a: '5'}] AS x CALL test.show(x.a) YIELD value RETURN value":  "Can't coerce `String(\"5\")` to Integer",
		"UNWIND [{a: true}] AS x CALL test.show(x.a) YIELD value RETURN value": "Can't coerce `Boolean('true')` to Integer",
		"UNWIND [{a: 5}] AS x CALL test.show(1, x.a) YIELD value RETURN value": "Can't coerce `Long(5)` to String",
	} {
		err := runErr(t, g, query)
		if want = "cypher: " + want; err.Error() != want || !errors.As(err, new(*TypeError)) {
			t.Errorf("%s: %v, want %s", query, err, want)
		}
		if status := gqlstatus.Of(err); status == nil || status.Code != "22G03" || fmt.Sprint(status.Cause.Code) != "22N37" {
			t.Errorf("%s: %+v", query, status)
		}
	}
	for _, query := range []string{"CALL test.show(5.5)", "CALL test.show('5')", "WITH 5 AS x CALL test.show(x + 1.0) YIELD value RETURN value", "CYPHER 25 UNWIND [5.5] AS x CALL test.show(x) YIELD value RETURN value"} {
		if err := runErr(t, g, query); !IsInputError(err) {
			t.Errorf("%s: %v", query, err)
		}
	}
}
