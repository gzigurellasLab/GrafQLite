package cypher

import (
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestCountOfPathsFromParameter(t *testing.T) {
	g := graph.New()
	run(t, g, "CREATE (a:A), (b:B) WITH a, b UNWIND range(1, 5) AS i CREATE (a)-[:R]->(:M)-[:R]->(b)")
	paths := func(selector string, count any) (any, error) {
		t.Helper()
		query := mustParse(t, "CYPHER 25 MATCH p = "+selector+" (:A)-[:R]->+(:B) RETURN count(p)")
		result, err := ExecParams(g, query, Params{"n": count})
		if err != nil {
			return nil, err
		}
		return result.Rows[0][0], nil
	}
	for _, selector := range []string{"ANY $n", "ANY $n PATHS", "ANY $n TRAIL PATHS", "SHORTEST $n", "SHORTEST $n PATHS"} {
		for count, want := range map[int64]int64{1: 1, 3: 3, 9: 5} {
			if got, err := paths(selector, count); err != nil || got != want {
				t.Errorf("%s with %d: %v, %v; want %d", selector, count, got, err, want)
			}
		}
		for _, wrong := range []struct {
			count         any
			message, kind string
		}{
			{int64(0), "Count requires positive integer argument, got `0`", "22003"},
			{int64(-1), "Count requires positive integer argument, got `-1`", "22003"},
			{2.0, "Expected Integer but got Double", "22G03"},
			{"a", "Expected Integer but got String", "22G03"},
			{nil, "Expected Integer but got NO_VALUE", "22G03"},
			{[]any{int64(1)}, "Expected Integer but got List", "22G03"},
		} {
			_, err := paths(selector, wrong.count)
			status := gqlstatus.Of(err)
			if status == nil || status.Code != wrong.kind || strings.TrimPrefix(err.Error(), "cypher: ") != wrong.message {
				t.Errorf("%s with %v: %v, want %s", selector, wrong.count, err, wrong.message)
			}
		}
	}
}
