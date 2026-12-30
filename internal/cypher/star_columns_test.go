package cypher

import (
	"errors"
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestColumnsAfterStar(t *testing.T) {
	for query, want := range map[string]string{
		"WITH 1 AS b, 2 AS a RETURN *, a + b":                                     "[a b a + b] [[2 1 3]]",
		"WITH 1 AS z, 2 AS a RETURN *, 3 AS m, 4 AS b":                            "[a z m b] [[2 1 3 4]]",
		"WITH 1 AS a, 2 AS b RETURN *, 3 AS a":                                    "[b a] [[2 3]]",
		"WITH 1 AS a, 2 AS b WITH *, b AS a, a AS b RETURN a, b":                  "[a b] [[2 1]]",
		"UNWIND [1, 1, 2] AS a RETURN *, count(*) AS c":                           "[a c] [[1 2] [2 1]]",
		"UNWIND [1, 1, 2] AS a RETURN DISTINCT *, a % 2 AS c":                     "[a c] [[1 1] [2 0]]",
		"UNWIND [3, 1, 2] AS a WITH *, a % 2 AS c ORDER BY c, a LIMIT 2 RETURN *": "[a c] [[2 0] [1 1]]",
		"UNWIND [1, 2] AS a WITH *, a * 2 AS b WHERE b = 4 RETURN *, a + b AS c":  "[a b c] [[2 4 6]]",
		"UNWIND [] AS a RETURN *, 1 AS c":                                         "[a c] []",
		"MATCH (n:Missing)-[r]->(m) WITH *, 1 AS c RETURN *":                      "[c m n r] []",
		"MATCH (n:Missing)-[r]->(m) WITH *, 1 AS c RETURN *, 2 AS d":              "[c m n r d] []",
		"CALL { WITH 1 AS z RETURN *, 2 AS y } RETURN *, 3 AS x":                  "[y z x] [[2 1 3]]",
		"WITH 1 AS a CALL (*) { RETURN a + 1 AS b } RETURN *, 5 AS d":             "[a b d] [[1 2 5]]",
		"WITH 1 AS b RETURN *, 2 AS a UNION ALL RETURN 3 AS b, 4 AS a":            "[b a] [[1 2] [3 4]]",
		"WITH 1 AS a RETURN *, a + count(*) AS c":                                 "[a c] [[1 2]]",
	} {
		result, err := Exec(graph.New(), mustParse(t, query))
		if err != nil {
			t.Errorf("%s: %v", query, err)
		} else if got := fmt.Sprint(result.Columns, result.Rows); got != want {
			t.Errorf("%s: got %s, want %s", query, got, want)
		}
	}
	for _, query := range []string{
		"RETURN *, 1 AS a",
		"WITH 1 AS a RETURN *,",
		"WITH 1 AS a RETURN *, *",
		"WITH 1 AS a RETURN a, *",
		"WITH 1 AS a RETURN *, a AS b, a AS b",
		"WITH 1 AS a WITH *, 2 RETURN a",
		"WITH 1 AS a CALL (a) { RETURN *, 2 AS b } RETURN *",
		"WITH 1 AS a CALL { WITH *, 2 AS b RETURN b } RETURN *",
	} {
		parsed, err := Parse(query)
		if err == nil {
			_, err = Exec(graph.New(), parsed)
		}
		if syntax := new(*SyntaxError); !errors.As(err, syntax) {
			t.Errorf("%s: got %v, want a syntax error", query, err)
		}
	}
}
