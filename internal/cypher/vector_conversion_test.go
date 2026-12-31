package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The results are those of Neo4j 2026.11.
func TestVectorConversions(t *testing.T) {
	for expression, want := range map[string]string{
		"toString(vector([1, 2], 2, FLOAT))":                                 "vector([1.0, 2.0], 2, FLOAT64)",
		"toString(vector([1.1, 1e20], 2, FLOAT32))":                          "vector([1.1, 1.0E20], 2, FLOAT32)",
		"toStringOrNull(vector([1, 2], 2, INT8))":                            "vector([1, 2], 2, INTEGER8)",
		"'a' + vector([1], 1, INT8)":                                         "avector([1], 1, INTEGER8)",
		"toStringList([vector([1], 1, INT)])[0]":                             "vector([1], 1, INTEGER64)",
		"toString(vector([1.5, -1.5, 2.9], 3, INT8))":                        "vector([1, -1, 2], 3, INTEGER8)",
		"toString(vector('[127.9]', 1, INT8))":                               "vector([127], 1, INTEGER8)",
		"toString(vector('[0x1F, 1_000]', 2, INT))":                          "vector([31, 1000], 2, INTEGER64)",
		"valueType(vector([1, 2], 2, FLOAT))":                                "VECTOR<FLOAT NOT NULL>(2) NOT NULL",
		"valueType(vector([1, 2], 2, INT))":                                  "VECTOR<INTEGER NOT NULL>(2) NOT NULL",
		"valueType([vector([1], 1, INT8), null])":                            "LIST<VECTOR<INTEGER8 NOT NULL>(1)> NOT NULL",
		"coalesce(toString(vector([1], 1, INT) < vector([2], 1, INT)), '-')": "-",
		"toString(vector([1], 1, INT) <= vector([1], 1, INT))":               "true",
	} {
		result, err := Exec(graph.New(), mustParse(t, "CYPHER 25 RETURN "+expression+" AS x"))
		if err != nil {
			t.Errorf("%s: %v", expression, err)
		} else if got := result.Rows[0][0]; got != want {
			t.Errorf("%s is %v, want %s", expression, got, want)
		}
	}
}

func TestVectorsInOrder(t *testing.T) {
	result, err := Exec(graph.New(), mustParse(t, `CYPHER 25
		UNWIND [1, 'a', vector([1], 1, FLOAT), vector([0, 1], 2, INT), vector([2], 1, INT), vector([1], 1, INT), vector([5], 1, INT8), [1]] AS v
		WITH v ORDER BY v
		RETURN toString(v) AS x`))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"[1]", "vector([5], 1, INTEGER8)", "vector([1], 1, INTEGER64)", "vector([2], 1, INTEGER64)",
		"vector([0, 1], 2, INTEGER64)", "vector([1.0], 1, FLOAT64)", "a", "1",
	}
	for i, row := range result.Rows {
		if row[0] != want[i] {
			t.Errorf("row %d is %v, want %s", i, row[0], want[i])
		}
	}
}
