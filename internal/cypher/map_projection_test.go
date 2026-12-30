package cypher

import (
	"errors"
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestVariablesInMapProjections(t *testing.T) {
	for projection, want := range map[string]string{
		"m{b}":               "map[b:2]",
		"m{.a, b}":           "map[a:1 b:2]",
		"m{b, .a, c: b + 1}": "map[a:1 b:2 c:3]",
		"m{.*, `b`}":         "map[a:1 b:2]",
		"m{.a, a}":           "map[a:5]",
		"m{a, .a}":           "map[a:1]",
		"m{.*, a}":           "map[a:5]",
		"m{a, .*}":           "map[a:5]",
		"m{a: 3, .*}":        "map[a:3]",
		"m{m}":               "map[m:map[a:1]]",
		"m{collected}":       "map[collected:[1]]",
	} {
		result, err := Exec(graph.New(), mustParse(t, "WITH {a: 1} AS m, 2 AS b, 5 AS a, [1] AS collected RETURN "+projection))
		if err != nil || fmt.Sprint(result.Rows[0][0]) != want {
			t.Errorf("%s: got %v, %v, want %s", projection, result, err, want)
		}
	}
	for _, query := range []string{
		"WITH {a: 1} AS m RETURN m{x}",
		"WITH {a: 1} AS m RETURN m{m.a}",
		"WITH {a: 1} AS m RETURN m{a + 1}",
		"RETURN {a: 1}{.a}",
		"WITH {a: 1} AS m RETURN (m){.a}",
		"WITH [{a: 1}] AS m RETURN m[0]{.a}",
		"WITH {b: {a: 1}} AS m RETURN m.b{.a}",
		"WITH {a: 1} AS m RETURN m{.a}{.a}",
	} {
		parsed, err := Parse(query)
		if err == nil {
			_, err = Exec(graph.New(), parsed)
		}
		if syntax := new(*SyntaxError); !errors.As(err, syntax) {
			t.Errorf("%s: got %v, want a syntax error", query, err)
		}
	}
}
