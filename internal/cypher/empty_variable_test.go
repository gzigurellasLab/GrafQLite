package cypher

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// Neo4j accepts an empty name between backticks for a variable.
func TestEmptyVariableNames(t *testing.T) {
	for query, want := range map[string]string{
		"WITH 1 AS `` RETURN ``":                                           "[] [[1]]",
		"WITH 1 AS ``, 2 AS b RETURN *":                                    "[ b] [[1 2]]",
		"WITH 1 AS `` RETURN `` + 1":                                       "[`` + 1] [[2]]",
		"MATCH (`` {k: 1}) RETURN ``.k AS k":                               "[k] [[1]]",
		"MATCH ()-[``]->() RETURN type(``) AS t":                           "[t] [[R]]",
		"MATCH `` = (:A)-->() RETURN length(``) AS l":                      "[l] [[1]]",
		"CALL { RETURN 1 AS `` } RETURN ``":                                "[] [[1]]",
		"WITH 1 AS `` CALL { WITH `` RETURN `` + 1 AS y } RETURN y":        "[y] [[2]]",
		"RETURN COLLECT { WITH 1 AS `` RETURN `` } AS x":                   "[x] [[[1]]]",
		"MATCH (``:A) SET ``.z = 3 REMOVE ``.k RETURN ``.z AS z":           "[z] [[3]]",
		"RETURN [`` IN [1, 2] | `` + 1] AS x":                              "[x] [[[2 3]]]",
		"CYPHER 25 WITH 1 AS `` CALL (``) { RETURN `` + 1 AS y } RETURN y": "[y] [[2]]",
		"RETURN reduce(`` = 0, x IN [1, 2] | `` + x) AS x":                 "[x] [[3]]",
		"UNWIND [2, 1] AS `` WITH `` ORDER BY `` RETURN ``":                "[] [[1] [2]]",
	} {
		g := graph.New()
		run(t, g, "CREATE (:A {k: 1})-[:R]->(:B {k: 2})")
		result, err := Exec(g, mustParse(t, query))
		if err != nil {
			t.Errorf("%s: %v", query, err)
		} else if got := fmt.Sprint(result.Columns, result.Rows); got != want {
			t.Errorf("%s: got %q, want %q", query, got, want)
		}
	}
	const query = "MATCH (n) RETURN `` + 1"
	err := AnalyzeQuery(mustParse(t, query))
	if err == nil || err.Error() != "cypher: Variable `` not defined" {
		t.Errorf("got %v", err)
	} else if _, place := ErrorPlace(err, query); place["offset"] != int64(17) {
		t.Errorf("got the place %v", place)
	}
}
