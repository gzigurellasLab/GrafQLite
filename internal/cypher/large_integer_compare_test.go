package cypher

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// 2^53 is the last integer up to which every INTEGER is also a FLOAT. The
// expected values come from Neo4j 5.26.
func TestLargeIntegersCompareExactly(t *testing.T) {
	const pair = "UNWIND [9007199254740993] AS a UNWIND [%s] AS b "
	integer, float := fmt.Sprintf(pair, "9007199254740992"), fmt.Sprintf(pair, "9007199254740992.0")
	for query, want := range map[string]string{
		integer + "RETURN a = b, a <> b, a < b, a <= b, a > b, a >= b":                                         "[[false true false false true true]]",
		float + "RETURN a = b, a <> b, a < b, a <= b, a > b, a >= b":                                           "[[false true false false true true]]",
		float + "RETURN b = a, b <> a, b < a, b <= a, b > a, b >= a":                                           "[[false true true true false false]]",
		float + "RETURN [a] = [b], a IN [b], [a] > [b], {k: a} = {k: b}":                                       "[[false false true false]]",
		"RETURN 9223372036854775807 > 9223372036854775806":                                                     "[[true]]",
		"RETURN -9223372036854775808 = -9223372036854775807":                                                   "[[false]]",
		"RETURN -9223372036854775808 < -9223372036854775807":                                                   "[[true]]",
		"UNWIND [9007199254740993, 9007199254740992] AS x RETURN x ORDER BY x":                                 "[[9007199254740992] [9007199254740993]]",
		"UNWIND [9223372036854775807, 9223372036854775806] AS x RETURN max(x), min(x)":                         "[[9223372036854775807 9223372036854775806]]",
		"UNWIND [1, 2] AS a UNWIND [1.0, 1.5, 1e300, -1e300] AS b RETURN collect([a = b, a < b])":              "[[[[true false] [false true] [false true] [false false] [false false] [false false] [false true] [false false]]]]",
		"UNWIND [1] AS a UNWIND [1.0 / 0.0, -1.0 / 0.0, 0.0 / 0.0] AS b RETURN collect([a = b, a < b, a > b])": "[[[[false true false] [false false true] [false false false]]]]",
	} {
		result, err := Exec(graph.New(), mustParse(t, query))
		if err != nil {
			t.Errorf("%s: %v", query, err)
		} else if got := fmt.Sprint(result.Rows); got != want {
			t.Errorf("%s = %s, want %s", query, got, want)
		}
	}
}

func TestLargeIntegerPropertiesCompareExactly(t *testing.T) {
	for _, indexed := range []bool{false, true} {
		g := graph.New()
		run := func(query string) *Result {
			t.Helper()
			result, err := Exec(g, mustParse(t, query))
			if err != nil {
				t.Fatalf("%s: %v", query, err)
			}
			return result
		}
		if indexed {
			catalog := graph.NewIndexCatalog()
			catalog.SetPropertyIndexes([]graph.PropertyIndex{{Name: "big", Label: "Big", Property: "v", Type: "RANGE"}})
			g.SetIndexCatalog(catalog)
		}
		run("UNWIND [[1, 9007199254740993], [2, 9007199254740992], [3, 9007199254740991], [4, 9007199254740992.0]] AS p CREATE (:Big {id: p[0], v: p[1]})")
		for where, want := range map[string]string{
			"n.v = 9007199254740993":                            "[[[1]]]",
			"n.v = 9007199254740992.0":                          "[[[2 4]]]",
			"n.v > 9007199254740992":                            "[[[1]]]",
			"n.v > 9007199254740992.0":                          "[[[1]]]",
			"n.v >= 9007199254740993":                           "[[[1]]]",
			"n.v < 9007199254740993":                            "[[[2 3 4]]]",
			"n.v < 9007199254740993 AND n.v > 9007199254740991": "[[[2 4]]]",
		} {
			query := "MATCH (n:Big) WHERE " + where + " WITH n ORDER BY n.id RETURN collect(n.id)"
			if got := fmt.Sprint(run(query).Rows); got != want {
				t.Errorf("index %t: %s = %s, want %s", indexed, where, got, want)
			}
		}
	}
}
