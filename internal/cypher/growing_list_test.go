package cypher

import (
	"fmt"
	"runtime"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestReduceBuildsLongLists(t *testing.T) {
	g := graph.New()
	for _, query := range []string{
		"RETURN size(reduce(s = [], i IN range(1, 20000) | s + i)) AS n",
		"RETURN size(reduce(s = [], i IN range(1, 20000) | s + [i])) AS n",
		"RETURN size(reduce(s = [], i IN range(1, 20000) | CASE WHEN i > 0 THEN s + i ELSE s END)) AS n",
		"RETURN size(reduce(s = [], i IN range(1, 10000) | s + i + i)) AS n",
		"CYPHER 25 RETURN size(reduce(s = [], i IN range(1, 20000) | s || [i])) AS n",
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		rows := run(t, g, query).Rows
		runtime.ReadMemStats(&after)
		if fmt.Sprint(rows) != "[[20000]]" {
			t.Errorf("%s: %v", query, rows)
		}
		if used := (after.TotalAlloc - before.TotalAlloc) >> 20; used > 100 {
			t.Errorf("%s: %d MiB", query, used)
		}
	}
}

// A list that got more elements must not change the lists before it.
func TestLongerListsLeaveShorterOnes(t *testing.T) {
	g := graph.New()
	for query, want := range map[string]string{
		"WITH range(1, 20) AS l WITH l + 1 AS a WITH a, a + 2 AS b WITH a, b, a + 3 AS c, b + 4 AS d, b + 5 AS e RETURN a[20..], b[20..], c[20..], d[20..], e[20..]": "[[[1] [1 2] [1 3] [1 2 4] [1 2 5]]]",
		"WITH reduce(p = [[], []], i IN range(1, 30) | [p[0] + i, p[0] + [-i]]) AS p RETURN p[0][27..], p[1][27..], size(p[1])":                                      "[[[28 29 30] [28 29 -30] 30]]",
		"WITH reduce(s = [[]], i IN range(1, 30) | s + [last(s) + i]) AS s RETURN [l IN s | size(l)][27..], s[3], s[30][28..]":                                       "[[[27 28 29 30] [1 2 3] [29 30]]]",
		"WITH [1] AS l RETURN l + null, l + [null], l + [[2]], l + [], l + 'a'":                                                                                      "[[<nil> [1 <nil>] [1 [2]] [1] [1 a]]]",
		"UNWIND [1, 2, 3] AS x WITH x, range(1, 20) + x AS l RETURN (l + 0)[20..] AS l":                                                                              "[[[1 0]] [[2 0]] [[3 0]]]",
	} {
		if got := fmt.Sprint(run(t, g, query).Rows); got != want {
			t.Errorf("%s: %s, want %s", query, got, want)
		}
	}
}
