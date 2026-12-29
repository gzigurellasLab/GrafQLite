package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// A simple CASE compares with `=`, where null is not equal to null.
func TestCaseNullDoesNotMatchNull(t *testing.T) {
	for query, want := range map[string]any{
		"RETURN CASE null WHEN null THEN 'match' ELSE 'other' END AS r":           "other",
		"RETURN CASE null WHEN 1 THEN 1 WHEN null THEN 'match' END AS r":          nil,
		"RETURN CASE [1, null] WHEN [1, null] THEN 'match' ELSE 'other' END AS r": "other",
		"RETURN CASE null WHEN IS NULL THEN 'match' ELSE 'other' END AS r":        "match",
		"RETURN CASE 1 WHEN 1.0 THEN 'match' ELSE 'other' END AS r":               "match",
	} {
		result, err := Exec(graph.New(), mustParse(t, query))
		if err != nil {
			t.Errorf("%s: %v", query, err)
		} else if got := result.Rows[0][0]; got != want {
			t.Errorf("%s = %v, want %v", query, got, want)
		}
	}
}
