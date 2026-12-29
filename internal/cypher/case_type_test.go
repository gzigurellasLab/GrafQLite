package cypher

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The expected values come from Neo4j 5.26.
func TestCaseTestsTypesAndMixesComparisons(t *testing.T) {
	for query, want := range map[string]string{
		"RETURN CASE 1 WHEN :: INTEGER THEN 'y' ELSE 'n' END":                            "[[y]]",
		"RETURN CASE 1.5 WHEN :: INTEGER | FLOAT THEN 'y' ELSE 'n' END":                  "[[y]]",
		"RETURN CASE null WHEN :: INTEGER THEN 'y' ELSE 'n' END":                         "[[y]]",
		"RETURN CASE null WHEN :: INTEGER NOT NULL THEN 'y' ELSE 'n' END":                "[[n]]",
		"RETURN CASE 'a' WHEN IS TYPED INTEGER THEN 'i' WHEN :: STRING THEN 's' END":     "[[s]]",
		"RETURN CASE 'a' WHEN IS NOT TYPED INTEGER THEN 'i' WHEN :: STRING THEN 's' END": "[[i]]",
		"RETURN CASE 1 WHEN :: STRING, > 0 THEN 'y' ELSE 'n' END":                        "[[y]]",
		"RETURN CASE 1 WHEN > 5, :: STRING, 1 THEN 'y' ELSE 'n' END":                     "[[y]]",
		"RETURN CASE 5 WHEN 1, > 3 THEN 'y' ELSE 'n' END":                                "[[y]]",
		"RETURN CASE 5 WHEN 1, > 7 THEN 'y' ELSE 'n' END":                                "[[n]]",
		"RETURN CASE null WHEN > 1, null THEN 'y' ELSE 'n' END":                          "[[n]]",
		"RETURN CASE 1 WHEN 2 + 3, -1 THEN 'y' ELSE 'n' END":                             "[[n]]",
		"RETURN CASE 'a' WHEN NOT :: STRING THEN 'y' ELSE 'n' END":                       "error",
		"RETURN CASE WHEN :: INTEGER THEN 'y' ELSE 'n' END":                              "error",
		"RETURN CASE WHEN true, false THEN 'y' ELSE 'n' END":                             "error",
	} {
		parsed, err := Parse(query)
		var result *Result
		if err == nil {
			result, err = Exec(graph.New(), parsed)
		}
		got := "error"
		if err == nil {
			got = fmt.Sprint(result.Rows)
		}
		if got != want {
			t.Errorf("%s = %s (%v), want %s", query, got, err, want)
		}
	}
}
