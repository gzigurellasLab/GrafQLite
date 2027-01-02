package cypher

import (
	"fmt"
	"testing"
)

// Rows that a WHERE refuses and rows of a group must cost little.
func TestRowsCostLittle(t *testing.T) {
	g, _ := ringGraph(t, 10_000)
	for query, limit := range map[string]float64{
		"UNWIND range(1, 10000) AS x WITH x, x + 1 AS y WHERE x + y < 0 RETURN count(*)": 70_000,
		"UNWIND range(1, 10000) AS x RETURN x % 10, count(x), sum(x) ORDER BY x % 10":    40_000,
		"MATCH (a:A)-->(b) RETURN count(b.id)":                                           90_000,
	} {
		run(t, g, query)
		if allocations := testing.AllocsPerRun(3, func() { run(t, g, query) }); allocations > limit {
			t.Errorf("%s: %.0f allocations", query, allocations)
		}
	}
}

func TestGroupsTakeValuesOfTheirFirstRow(t *testing.T) {
	g := fixture(t)
	for query, want := range map[string]string{
		"UNWIND [[1, 0.0], [2, 1.0], [3, 1.0]] AS x RETURN percentileDisc(x[0], x[1])":               "[[1]]",
		"UNWIND [1, 1.0, 2, null, null] AS x RETURN x, count(*), count(x), collect(x)":               "[[1 2 2 [1 1]] [2 1 1 [2]] [<nil> 2 0 []]]",
		"UNWIND [1, 2, 3] AS x RETURN x % 2 AS odd, sum(x) + count(*) AS n ORDER BY odd DESC":        "[[1 6] [0 3]]",
		"UNWIND [] AS x RETURN count(x), sum(x), collect(x)":                                         "[[0 0 []]]",
		"UNWIND [1, 2] AS x UNWIND [3, 4] AS y RETURN collect(DISTINCT x) AS xs, y, max(x + y) AS m": "[[[1 2] 3 5] [[1 2] 4 6]]",
	} {
		if rows := fmt.Sprint(run(t, g, query).Rows); rows != want {
			t.Errorf("%s: %s, want %s", query, rows, want)
		}
	}
}
