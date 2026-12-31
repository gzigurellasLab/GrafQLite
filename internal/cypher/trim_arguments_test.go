package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The results are those of Neo4j 2026.11.
func TestTrimWithArguments(t *testing.T) {
	for expression, want := range map[string]any{
		"trim('BOTH', ' a ') + '|'":         "a|",
		"trim('leading', ' a ') + '|'":      "a |",
		"trim('TRAILING', 'a', 'abca')":     "abc",
		"trim('LEAD' + 'ING', 'a', 'abca')": "bca",
		"trim('BOTH', 'a', 'abca')":         "bc",
		"trim('BOTH', null, 'abca')":        nil,
		"trim('BOTH', 'a', null)":           nil,
		"trim(null, 'abca')":                nil,
	} {
		result, err := Exec(graph.New(), mustParse(t, "RETURN "+expression+" AS x"))
		if err != nil {
			t.Errorf("%s: %v", expression, err)
		} else if got := result.Rows[0][0]; got != want {
			t.Errorf("%s is %v, want %v", expression, got, want)
		}
	}
	err := runErr(t, graph.New(), "RETURN trim('LEAD', 'a', 'abca') AS x")
	if want := "cypher: Unknown trim specification. Valid values are: LEADING, TRAILING, BOTH."; err.Error() != want {
		t.Errorf("got %q, want %q", err, want)
	}
	if _, err := Parse("RETURN trim('BOTH', 'a', 'b', 'c') AS x"); err == nil {
		t.Error("trim() took four arguments")
	}
}
