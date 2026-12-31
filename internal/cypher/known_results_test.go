package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestNothingIsReadAfterTheResultIsKnown(t *testing.T) {
	for expression, want := range map[string]any{
		"coalesce(1, 1 / a)":                         int64(1),
		"coalesce(null, 2, 1 / a)":                   int64(2),
		"coalesce(1, date('x'))":                     int64(1),
		"1 / a = 1 OR true":                          true,
		"1 / a = 1 AND false":                        false,
		"any(x IN [2, 1, 0] WHERE 1 / x = 1)":        true,
		"any(x IN [null, 1, 0] WHERE 1 / x = 1)":     true,
		"all(x IN [1, 2, 0] WHERE 1 / x = 1)":        false,
		"none(x IN [1, 0] WHERE 1 / x = 1)":          false,
		"single(x IN [1, 1, 0] WHERE 1 / x = 1)":     false,
		"any(x IN [true, 'a'] WHERE x)":              true,
		"single(x IN [null, 1, 1, 0] WHERE 1/x = 1)": false,
	} {
		result, err := Exec(graph.New(), mustParse(t, "UNWIND [0] AS a RETURN "+expression))
		if err != nil {
			t.Errorf("%s: %v", expression, err)
		} else if got := result.Rows[0][0]; got != want {
			t.Errorf("%s = %v, want %v", expression, got, want)
		}
	}
	for _, expression := range []string{
		"coalesce(null, 1 / a, 1)", "1 / a = 1 OR a = 0", "1 / a = 1 AND a = 1", "any(x IN [0, 1] WHERE 1 / x = 1)", "all(x IN [1, 0] WHERE 1 / x = 1)", "single(x IN [1, 0, 1] WHERE 1 / x = 1)",
	} {
		if _, err := Exec(graph.New(), mustParse(t, "UNWIND [0] AS a RETURN "+expression)); err == nil {
			t.Errorf("%s has no error", expression)
		}
	}
}
