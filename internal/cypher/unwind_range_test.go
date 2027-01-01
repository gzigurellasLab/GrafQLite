package cypher

import (
	"fmt"
	"testing"
)

// The list would need more memory than any computer has.
func TestUnwindOfLongRange(t *testing.T) {
	g := fixture(t)
	for query, want := range map[string]string{
		"UNWIND range(1, 1000000000000) AS x RETURN x LIMIT 2":                                                  "[[1] [2]]",
		"UNWIND range(1, 1000000000000) AS x WITH x WHERE x % 2 = 0 RETURN x LIMIT 2":                           "[[2] [4]]",
		"UNWIND range(5, -9223372036854775807, -3) AS x WITH x LIMIT 3 RETURN sum(x)":                           "[[6]]",
		"UNWIND [1, 2] AS a UNWIND range(a, a * 1000000000000) AS x RETURN a, x LIMIT 2":                        "[[1 1] [1 2]]",
		"UNWIND range(9223372036854775806, 9223372036854775807) AS x RETURN x":                                  "[[9223372036854775806] [9223372036854775807]]",
		"UNWIND [2, 0, 3] AS a UNWIND range(1, a) AS x RETURN a, x":                                             "[[2 1] [2 2] [3 1] [3 2] [3 3]]",
		"UNWIND range(1, 10000) AS x RETURN count(x), sum(x), min(x), max(x)":                                   "[[10000 50005000 1 10000]]",
		"CYPHER 25 FOR x IN range(1, 1000000000000) RETURN x LIMIT 1":                                           "[[1]]",
		"UNWIND range(1, 3) AS x CALL (x) { UNWIND range(1, 1000000000000) AS y RETURN y LIMIT 1 } RETURN x, y": "[[1 1] [2 1] [3 1]]",
	} {
		if got := fmt.Sprint(run(t, g, query).Rows); got != want {
			t.Errorf("%s:\n got %s\nwant %s", query, got, want)
		}
	}
	for _, query := range []string{"UNWIND range(1, 2, 0) AS x RETURN x", "UNWIND range('a', 2) AS x RETURN x", "UNWIND range(1, 2.5) AS x RETURN x"} {
		if got, want := runErr(t, g, query).Error(), runErr(t, g, "RETURN "+query[len("UNWIND "):len(query)-len(" AS x RETURN x")]).Error(); got != want {
			t.Errorf("%s:\n got %s\nwant %s", query, got, want)
		}
	}
}
