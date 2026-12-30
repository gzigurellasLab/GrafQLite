package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestParameterNames(t *testing.T) {
	params := Params{"a b": int64(1), "a`b": int64(2), "p": int64(3), "1a": int64(4), "": int64(5), "a$b": int64(6), "m": map[string]any{"k": int64(7)}}
	for parameter, want := range map[string]int64{
		"$`a b`":     1,
		"$ `a b`":    1,
		"$`a``b`":    2,
		"$`p`":       3,
		"$ p":        3,
		"$/* c */ p": 3,
		"$1a":        4,
		"$``":        5,
		"$a$b":       6,
		"$`m`.k":     7,
	} {
		result, err := ExecParams(graph.New(), mustParse(t, "RETURN "+parameter), params)
		if err != nil {
			t.Errorf("%s: %v", parameter, err)
		} else if result.Rows[0][0] != want || result.Columns[0] != parameter {
			t.Errorf("%s: got %v in %q, want %d", parameter, result.Rows[0][0], result.Columns[0], want)
		}
	}
	for _, parameter := range []string{"$", "$-1", "$'p'", "$$p", "$`p", "$ /* p"} {
		if _, err := Parse("RETURN " + parameter); err == nil {
			t.Errorf("%s was accepted", parameter)
		}
	}
}
