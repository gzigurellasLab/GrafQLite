package cypher

import (
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestDistinctInFunctionCalls(t *testing.T) {
	for _, call := range []string{
		"date(DISTINCT '2020-01-01') = date('2020-01-01')",
		"date(DISTINCT) = date()",
		"date.realtime(DISTINCT) IS NOT NULL",
		"duration(DISTINCT 'P1D') = duration('P1D')",
		"date.truncate(DISTINCT 'month', date('2020-01-05')) = date('2020-01-01')",
		"duration.between(DISTINCT date('2020-01-05'), date('2020-01-06')) = duration('P1D')",
	} {
		if rows := run(t, graph.New(), "CYPHER 25 RETURN "+call).Rows; rows[0][0] != true {
			t.Errorf("%s: %v", call, rows)
		}
	}
	for query, message := range map[string]string{
		"CYPHER 25 RETURN ABS(DISTINCT 1)":                          "Invalid use of DISTINCT with function 'ABS' (line 1, column 18 (offset: 17))",
		"CYPHER 25 RETURN coll.sort(DISTINCT [1])":                  "Invalid use of DISTINCT with function 'sort' (line 1, column 18 (offset: 17))",
		"CYPHER 25 MATCH (n) WHERE size(DISTINCT n.x) > 1 RETURN n": "Invalid use of DISTINCT with function 'size' (line 1, column 27 (offset: 26))",
		"CYPHER 25 RETURN abs(1), abs(DISTINCT 1)":                  "Invalid use of DISTINCT with function 'abs' (line 1, column 26 (offset: 25))",
		"CYPHER 25 RETURN foo(DISTINCT 1)":                          "Unknown function 'foo' (line 1, column 18 (offset: 17))",
		"CYPHER 5 RETURN foo(DISTINCT 1)":                           "Invalid use of DISTINCT with function 'foo' (line 1, column 17 (offset: 16))",
		"CYPHER 5 RETURN date(DISTINCT '2020-01-01')":               "Invalid use of DISTINCT with function 'date' (line 1, column 17 (offset: 16))",
		"CYPHER 25 RETURN size(*)":                                  "Invalid input '*': expected an expression, ')', 'ALL' or 'DISTINCT' (line 1, column 23 (offset: 22))",
		"CYPHER 25 RETURN sum(*)":                                   "Invalid input '*': expected an expression, ')', 'ALL' or 'DISTINCT' (line 1, column 22 (offset: 21))",
	} {
		err := runErr(t, graph.New(), query)
		place, _ := ErrorPlace(err, query)
		if got := err.Error() + place; !strings.HasPrefix(got, "cypher: "+message+"\n") {
			t.Errorf("%s:\n got %s\nwant %s", query, got, message)
		}
	}
}
