package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// a <> b is NOT a = b, also where the answer is not known.
func TestNotEqualIsTheOppositeOfEqual(t *testing.T) {
	values := []string{
		"[1, null]", "[null]", "['a']", "[1, 2]", "[]", "{a: 1}", "{a: null}", "{b: null}", "{}", "null", "1", "'a'", "0.0 / 0", "[0.0 / 0]", "[[1, null]]",
	}
	for _, left := range values {
		for _, right := range values {
			query := "WITH " + left + " AS a, " + right + " AS b RETURN coalesce(toString(a <> b), 'null') AS x, coalesce(toString(NOT a = b), 'null') AS y"
			result, err := Exec(graph.New(), mustParse(t, query))
			if err != nil {
				t.Errorf("%s: %v", query, err)
			} else if row := result.Rows[0]; row[0] != row[1] {
				t.Errorf("%s <> %s is %v, and NOT %s = %s is %v", left, right, row[0], left, right, row[1])
			}
		}
	}
}

func TestUnknownDifferenceIsFilteredOut(t *testing.T) {
	g := graph.New()
	result, err := Exec(g, mustParse(t, "UNWIND [[1, null], [2, 1], [1]] AS l WITH l WHERE l <> [1, 1] RETURN l"))
	if err != nil || len(result.Rows) != 2 {
		t.Errorf("got %v and %v, want the rows [2, 1] and [1]", result, err)
	}
}
