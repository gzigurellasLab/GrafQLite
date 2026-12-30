package cypher

import (
	"reflect"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// Drivers read a value by the name of its column, which is the text of the
// expression in the query. The expected names come from Neo4j 5.26 and 2026.11.
func TestColumnNamesAreTheQueryText(t *testing.T) {
	for query, want := range map[string][]string{
		"RETURN 1  +   2":                                      {"1  +   2"},
		"RETURN 1\n+\n2 ;":                                     {"1\n+\n2"},
		"RETURN 1 /* c */ + 2 /* d */ , 3 // x\n":              {"1 /* c */ + 2", "3"},
		"RETURN DISTINCT 1+1 ORDER BY 1+1 LIMIT 1":             {"1+1"},
		"RETURN true, TRUE, null, NULL, 1.0, 1e3, .5, 0x1F":    {"true", "TRUE", "null", "NULL", "1.0", "1e3", ".5", "0x1F"},
		"RETURN 'é' + 'ü', 'x', \"x\", 'a\\'b'":                {"'é' + 'ü'", "'x'", `"x"`, `'a\'b'`},
		"RETURN toUpper('a'), COUNT(*), count( * )":            {"toUpper('a')", "COUNT(*)", "count( * )"},
		"RETURN EXISTS { MATCH (n:N) }, COUNT { (:N) }":        {"EXISTS { MATCH (n:N) }", "COUNT { (:N) }"},
		"RETURN size([(a:N)-->(b) | a.x])":                     {"size([(a:N)-->(b) | a.x])"},
		"WITH 1 AS n RETURN n is null, n IS :: INTEGER":        {"n is null", "n IS :: INTEGER"},
		"WITH {x: 1} AS a RETURN a . x, a.`x`, (a.x)":          {"a . x", "a.`x`", "(a.x)"},
		"UNWIND [1, 2] AS x RETURN x%2, count(*) ORDER BY x%2": {"x%2", "count(*)"},
		"CYPHER 25 RETURN 1  +1":                               {"1  +1"},
		"RETURN 1+1 UNION RETURN 1+1":                          {"1+1"},
		// A variable gives its name, without parentheses or backticks.
		"WITH 1 AS a, 2 AS `b c` RETURN ((a)), `b c`": {"a", "b c"},
		"WITH 1 AS a, 2 AS `b c` RETURN `b c` + 1":    {"`b c` + 1"},
	} {
		result, err := Exec(graph.New(), mustParse(t, query))
		if err != nil {
			t.Errorf("%s: %v", query, err)
		} else if !reflect.DeepEqual(result.Columns, want) {
			t.Errorf("%s\n got %q\nwant %q", query, result.Columns, want)
		}
	}
}

func TestOrderByAProjectedExpressionIgnoresItsSpelling(t *testing.T) {
	result, err := Exec(graph.New(), mustParse(t, "UNWIND [3, 1, 2, 1] AS x RETURN x * 10, COUNT( * ) ORDER BY count(*) DESC, x*10"))
	if err != nil {
		t.Fatal(err)
	}
	want := [][]any{{int64(10), int64(2)}, {int64(20), int64(1)}, {int64(30), int64(1)}}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("got %v, want %v", result.Rows, want)
	}
}

func TestColumnNamesMustBeUniqueAndEqualInUnion(t *testing.T) {
	for query, want := range map[string]string{
		"RETURN 1, 1":                     "result columns with the same name",
		"RETURN 1 AS `1`, 1":              "result columns with the same name",
		"RETURN 1+1 UNION RETURN 1 + 1":   "same return column names",
		"RETURN 1+1, 1 + 1":               "",
		"WITH 1 AS a RETURN a, (a) + 0":   "",
		"RETURN 1+1 UNION ALL RETURN 1+1": "",
	} {
		_, err := Exec(graph.New(), mustParse(t, query))
		if (err == nil) != (want == "") || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", query, err, want)
		}
	}
}
