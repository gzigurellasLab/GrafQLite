package cypher

import (
	"runtime"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/memlimit"
)

func TestUnwindKeepsOnlySomeRows(t *testing.T) {
	g := graph.New()
	run(t, g, "UNWIND range(1, 10) AS i CREATE (:A {k: i})")
	for query, want := range map[string]any{
		"UNWIND range(1, 1000) AS a UNWIND range(1, 1000) AS b RETURN count(*)":                               int64(1000000),
		"UNWIND range(1, 1000) AS a FOR b IN range(1, 1000) RETURN sum(b)":                                    int64(500500000),
		"MATCH (n:A) UNWIND range(1, 100000) AS a WITH n, a WHERE a % 2 = 0 RETURN sum(n.k)":                  int64(2750000),
		"MATCH (n:A {k: 3}) UNWIND range(1, 1000000) AS a RETURN sum(n.k)":                                    int64(3000000),
		"WITH 2 AS x UNWIND range(1, 1000000) AS a LET y = a * x RETURN max(y)":                               int64(2000000),
		"UNWIND range(1, 1000) AS a UNWIND range(1, 1000) AS b WITH a + b AS c RETURN count(DISTINCT c)":      int64(1999),
		"UNWIND range(1, 1000) AS a UNWIND range(1, 1000) AS b WITH * LIMIT 3 RETURN sum(b)":                  int64(6),
		"UNWIND range(1, 1000) AS a MATCH (n:A) UNWIND range(1, 100) AS b RETURN count(*)":                    int64(1000000),
		"MATCH (n:A) WITH count(*) AS c UNWIND range(1, 1000) AS a UNWIND range(1, 1000) AS b RETURN sum(c)":  int64(10000000),
		"UNWIND range(1, 1000) AS a CALL (a) { UNWIND range(1, 1000) AS b RETURN sum(b) AS s } RETURN sum(s)": int64(500500000),
		"UNWIND range(1, 1000000) AS a RETURN a, a % 7 AS b ORDER BY b DESC, a DESC SKIP 1 LIMIT 2":           int64(999991),
		"UNWIND range(1, 1000000) AS a WITH a ORDER BY a DESC LIMIT 5 RETURN sum(a)":                          int64(4999990),
		"MATCH (n:A) UNWIND range(1, 100000) AS a RETURN * ORDER BY a, n.k LIMIT 1":                           int64(1),
	} {
		runtime.GC()
		var before runtime.MemStats
		runtime.ReadMemStats(&before)
		restore := memlimit.SetForTest(before.HeapAlloc + 150<<20)
		result, err := Exec(g, mustParse(t, "CYPHER 25 "+query))
		restore()
		if err != nil {
			t.Errorf("%s: %v", query, err)
		} else if got := result.Rows[0][0]; got != want {
			t.Errorf("%s: got %v, want %v", query, got, want)
		}
	}
}

func TestUnwindInBlocksKeepsVariables(t *testing.T) {
	g := graph.New()
	for query, want := range map[string][]string{
		"UNWIND [1, 2] AS a UNWIND [3, 4] AS b WITH * LIMIT 3 RETURN *":                            {"a", "b"},
		"UNWIND [] AS a UNWIND [3, 4] AS b WITH * LIMIT 3 RETURN *":                                {"a", "b"},
		"WITH 1 AS x, 2 AS y UNWIND [1, 2] AS a WITH a, y UNWIND [y] AS b WITH * LIMIT 3 RETURN *": {"a", "b", "y"},
		"UNWIND [1, 2] AS a UNWIND [a, 5] AS a WITH * LIMIT 3 RETURN *":                            {"a"},
	} {
		result := run(t, g, query)
		if len(result.Columns) != len(want) {
			t.Errorf("%s: columns %v, want %v", query, result.Columns, want)
		}
	}
	rows := run(t, g, "UNWIND [1, 2] AS a UNWIND [a, 5] AS b WITH * LIMIT 3 RETURN a, b").Rows
	if len(rows) != 3 || rows[0][1] != int64(1) || rows[1][1] != int64(5) || rows[2][0] != int64(2) {
		t.Errorf("rows %v", rows)
	}
}
