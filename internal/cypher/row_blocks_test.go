package cypher

import (
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// mostMemory returns the most memory in use when a test function runs, above
// that before the query.
func mostMemory(t *testing.T, g *graph.Graph, query string, params Params) (uint64, *Result) {
	t.Helper()
	var most uint64
	calls := 0
	err := RegisterUserFunction("tests.memory", "Reads the memory in use.", "tests.memory() :: BOOLEAN", "BOOLEAN", 0, 0, nil, func([]any) (any, error) {
		if calls++; calls%20000 == 0 {
			runtime.GC()
			var now runtime.MemStats
			runtime.ReadMemStats(&now)
			most = max(most, now.HeapAlloc)
		}
		return true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer UnregisterUserFunction("tests.memory")
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	result, err := ExecParams(g, mustParse(t, query), params)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return most - min(most, before.HeapAlloc), result
}

func TestGroupingDoesNotKeepItsRows(t *testing.T) {
	const lines = 100_000
	file := Params{"file": writeCSV(t, "id,name\n"+strings.Repeat("1,the name of a person\n", lines))}
	g := graph.New()
	run(t, g, fmt.Sprintf("UNWIND range(1, %d) AS i CREATE (:Person)", lines))
	for query, want := range map[string]string{
		"LOAD CSV WITH HEADERS FROM $file AS line WITH line WHERE tests.memory() RETURN count(line)":                         "[[100000]]",
		"LOAD CSV WITH HEADERS FROM $file AS line WITH line WHERE tests.memory() WITH line.id AS id, count(*) AS c RETURN *": "[[100000 1]]",
		"MATCH (n:Person) WITH n, range(1, 20) AS list WHERE tests.memory() RETURN count(n), count(list)":                    "[[100000 100000]]",
	} {
		used, result := mostMemory(t, g, query, file)
		if got := fmt.Sprint(result.Rows); got != want {
			t.Errorf("%s = %s, want %s", query, got, want)
		}
		if used > 20<<20 {
			t.Errorf("%s needs %d MB", query, used>>20)
		}
	}
}
