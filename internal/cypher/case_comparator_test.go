package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The results are those of Neo4j 2026.11.
func TestCaseComparesWithInAndContains(t *testing.T) {
	for query, want := range map[string]string{
		"RETURN CASE 1 WHEN IN [1, 2] THEN 'yes' ELSE 'no' END AS x":                "yes",
		"RETURN CASE 3 WHEN IN [1, 2] THEN 'yes' ELSE 'no' END AS x":                "no",
		"RETURN CASE null WHEN IN [null] THEN 'yes' ELSE 'no' END AS x":             "no",
		"RETURN CASE 1 WHEN 2, IN [1], 3 THEN 'yes' ELSE 'no' END AS x":             "yes",
		"RETURN CASE 1 WHEN IN COLLECT { RETURN 1 } THEN 'yes' ELSE 'no' END AS x":  "yes",
		"WITH [1] AS list RETURN CASE 1 WHEN IN list THEN 'yes' ELSE 'no' END AS x": "yes",
		"RETURN CASE 'abc' WHEN CONTAINS 'b' THEN 'yes' ELSE 'no' END AS x":         "yes",
		"RETURN CASE 'abc' WHEN CONTAINS ('d') THEN 'yes' ELSE 'no' END AS x":       "no",
		// Variables with the names of operators.
		"WITH 1 AS in RETURN CASE 1 WHEN in THEN 'yes' ELSE 'no' END AS x":         "yes",
		"WITH 1 AS in RETURN CASE 1 WHEN in, 2 THEN 'yes' ELSE 'no' END AS x":      "yes",
		"WITH {a: 1} AS in RETURN CASE 1 WHEN in.a THEN 'yes' ELSE 'no' END AS x":  "yes",
		"WITH 2 AS starts RETURN CASE 2 WHEN starts THEN 'yes' ELSE 'no' END AS x": "yes",
		"WITH 2 AS is RETURN CASE 2 WHEN is THEN 'yes' ELSE 'no' END AS x":         "yes",
	} {
		result, err := Exec(graph.New(), mustParse(t, "CYPHER 25 "+query))
		if err != nil {
			t.Errorf("%s: %v", query, err)
		} else if got := result.Rows[0][0]; got != want {
			t.Errorf("%s: got %v, want %s", query, got, want)
		}
	}
	// In Cypher 5, IN is a variable here.
	query, err := Parse("CYPHER 5 WITH [1] AS in RETURN CASE 1 WHEN in[0] THEN 'yes' ELSE 'no' END AS x")
	if err != nil {
		t.Fatal(err)
	}
	if result, err := Exec(graph.New(), query); err != nil || result.Rows[0][0] != "yes" {
		t.Errorf("got %v and %v", result, err)
	}
}
