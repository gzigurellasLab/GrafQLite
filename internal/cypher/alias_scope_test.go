package cypher

import (
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// An alias hides a variable of the same name in ORDER BY and WHERE, but ORDER
// BY can repeat a projected expression. Checked on Neo4j 5.26.31.
func TestAliasHidesVariable(t *testing.T) {
	for query, want := range map[string][]any{
		`UNWIND [{k: 2}, {k: 1}] AS m WITH m.k AS m WHERE m + 1 = 2 RETURN m`:            {int64(1)},
		`UNWIND [{k: 2}, {k: 1}] AS m RETURN m.k AS m ORDER BY m + 1`:                    {int64(1), int64(2)},
		`UNWIND [{k: 2}, {k: 1}] AS m RETURN m.k AS m ORDER BY m.k`:                      {int64(1), int64(2)},
		`UNWIND [{k: 2}, {k: 1}] AS m WITH m.k AS m ORDER BY m.k RETURN m`:               {int64(1), int64(2)},
		`UNWIND [{k: 2}, {k: 1}] AS m RETURN DISTINCT m.k AS m ORDER BY m.k`:             {int64(1), int64(2)},
		`UNWIND [{k: 2}, {k: 1}] AS m RETURN m.k AS m, count(*) AS c ORDER BY m.k`:       {int64(1), int64(2)},
		`UNWIND [{k: 2}, {k: 1}] AS m RETURN m.k AS x, -m.k AS m ORDER BY m`:             {int64(2), int64(1)},
		`UNWIND [[1, 2], [1]] AS l RETURN size(l) AS l ORDER BY size(l)`:                 {int64(1), int64(2)},
		`UNWIND [1, 2] AS x UNWIND [3, 4] AS y WITH x AS y, y AS x WHERE x = 3 RETURN y`: {int64(1), int64(2)},
		`UNWIND [1, 2] AS x UNWIND [4, 3] AS y RETURN x AS y, y AS x ORDER BY x, y DESC`: {int64(2), int64(1), int64(2), int64(1)},
	} {
		if got := col(run(t, graph.New(), query), 0); !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %v, want %v", query, got, want)
		}
	}
	runErr(t, graph.New(), `UNWIND [{k: 2}, {k: 1}] AS m WITH m.k AS m WHERE m.k = 1 RETURN m`)
	runErr(t, graph.New(), `UNWIND [{k: 2}, {k: 1}] AS m RETURN m.k AS m ORDER BY m.k + 1`)
}
