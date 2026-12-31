package cypher

import (
	"errors"
	"runtime"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/memlimit"
)

func TestQueryThatNeedsTooMuchMemoryFails(t *testing.T) {
	g := fixture(t)
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	defer memlimit.SetForTest(before.HeapAlloc + 100<<20)()
	for _, query := range []string{
		"RETURN size(range(0, 9223372036854775807))",
		"RETURN size(range(-9223372036854775808, 9223372036854775807))",
		"RETURN size(range(1, 1000000000))",
		"UNWIND range(1, 10000) AS x UNWIND range(1, 10000) AS y RETURN size(collect(x + y))",
		"UNWIND range(1, 10000) AS x UNWIND range(1, 10000) AS y WITH x, y ORDER BY x + y RETURN max(x)",
		"UNWIND range(1, 10000) AS x UNWIND range(1, 10000) AS y RETURN x, y",
		"UNWIND range(1, 10000) AS x UNWIND range(1, 10000) AS y RETURN DISTINCT x * 10000 + y",
		"RETURN size(reduce(list = [0], x IN range(1, 40) | list + list))",
		"RETURN size(reduce(text = 'a', x IN range(1, 40) | text + text))",
		"RETURN [x IN range(1, 10000) | [y IN range(1, 10000) | x + y]]",
		"RETURN [x IN range(1, 100000) | range(1, 100000)]",
	} {
		var limit *memlimit.Error
		if err := runErr(t, g, query); !errors.As(err, &limit) {
			t.Errorf("%s: error %v, want the memory limit", query, err)
		}
	}
	if got := run(t, g, "UNWIND range(1, 100000) AS x RETURN count(x)").Rows[0][0]; got != int64(100000) {
		t.Errorf("a small query after that: got %v", got)
	}
}

// The rows must not get their memory before the check of the limit: one large
// allocation can end the server.
func TestPatternsWithoutRelationshipReserveNoMemory(t *testing.T) {
	g := fixture(t)
	run(t, g, "UNWIND range(1, 400) AS i CREATE (:Many)")
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	defer memlimit.SetForTest(before.HeapAlloc + 200<<20)()
	var limit *memlimit.Error
	if err := runErr(t, g, "MATCH (a:Many), (b:Many), (c:Many) RETURN a, b, c"); !errors.As(err, &limit) {
		t.Errorf("error %v, want the memory limit", err)
	}
	runtime.ReadMemStats(&after)
	if allocated := (after.TotalAlloc - before.TotalAlloc) >> 20; allocated > 2000 {
		t.Errorf("the query allocated %d MiB", allocated)
	}
}
