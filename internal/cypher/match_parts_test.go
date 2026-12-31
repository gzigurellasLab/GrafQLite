package cypher

import (
	"runtime"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/memlimit"
)

// All rows of the products together would need gigabytes.
func TestSeparatePatternsKeepOnlySomeRows(t *testing.T) {
	g := graph.New()
	run(t, g, "UNWIND range(1, 150) AS i CREATE (:N {k: i})-[:R {k: i}]->(:M {k: i})")
	for query, want := range map[string]int64{
		"MATCH (a:N), (b:N), (c:M) RETURN count(*)":                                                    3375000,
		"MATCH (a:N), (b:N), (c:M) WHERE a.k < 3 AND c.k <= b.k RETURN count(*)":                       22650,
		"MATCH (a:N), (b:N), (c:M) WHERE a.k <= b.k AND b.k <= c.k AND a.k > 100 RETURN count(*)":      22100,
		"MATCH ()-[r1:R]->(), ()-[r2:R]->(), ()-[r3:R]->() RETURN count(*)":                            3307800,
		"MATCH REPEATABLE ELEMENTS ()-[r1:R]->(), ()-[r2:R]->(), ()-[r3:R]->() RETURN count(*)":        3375000,
		"MATCH p = (a:N)-->(), q = (b:N), (c:N) WHERE length(p) = 1 AND length(q) = 0 RETURN count(*)": 3375000,
		"UNWIND [1, 2] AS x MATCH (a:N), (b:N), (c:M) WHERE a.k = x RETURN count(*)":                   45000,
		"MATCH (a:N), (b:N), (a)-[r]->(c) WHERE b.k = 7 RETURN sum(c.k)":                               11325,
	} {
		runtime.GC()
		var before runtime.MemStats
		runtime.ReadMemStats(&before)
		restore := memlimit.SetForTest(before.HeapAlloc + 200<<20)
		result, err := Exec(g, mustParse(t, "CYPHER 25 "+query))
		restore()
		if err != nil {
			t.Errorf("%s: %v", query, err)
		} else if got := result.Rows[0][0]; got != want {
			t.Errorf("%s: got %v, want %v", query, got, want)
		}
	}
	if columns := run(t, g, "MATCH (a:N), (b:N), (:M) WITH * LIMIT 1 RETURN *").Columns; len(columns) != 2 {
		t.Errorf("columns %v", columns)
	}
}

// Each pair of the nodes would take minutes.
func TestSeparatePatternsAreJoined(t *testing.T) {
	g := graph.New()
	run(t, g, "UNWIND range(1, 20000) AS i CREATE (:N {k: i}), (:M {k: i})")
	for _, query := range []string{
		"MATCH (a:N), (b:M) WHERE a.k = b.k RETURN count(*)",
		"MATCH (a:N) MATCH (b:M) WHERE a.k = b.k RETURN count(*)",
		"MATCH (a:N), (b:M), (c:N) WHERE a.k = b.k AND c.k = b.k RETURN count(*)",
		"MATCH (a:N) MATCH (b:M {k: a.k}) RETURN count(*)",
	} {
		if got := run(t, g, query).Rows[0][0]; got != int64(20000) {
			t.Errorf("%s: got %v", query, got)
		}
	}
}
