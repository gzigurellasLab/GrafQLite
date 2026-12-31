package cypher

import (
	"fmt"
	"strings"
	"testing"
)

const groupedRows = "UNWIND [{a: 1, b: 2}, {a: 1, b: 3}, {a: 2, b: 9}] AS n "

// The results were observed on Neo4j 2026.11.
func TestWhereAndOrderByWithAggregates(t *testing.T) {
	g := fixture(t)
	for query, want := range map[string]string{
		"WITH n.a AS a, count(*) AS c WHERE count(*) > 1 RETURN a, c":                                       "[[1 2]]",
		"WITH n.a AS a, count(*) + 1 AS c WHERE count(*) + 1 > 2 RETURN a, c":                               "[[1 3]]",
		"WITH DISTINCT n.a AS a, count(*) AS c WHERE count(*) > 1 RETURN a":                                 "[[1]]",
		"WITH count(*) AS c WHERE count(*) > 2 RETURN c":                                                    "[[3]]",
		"WITH n.a AS a, collect(n.b) AS c WHERE any(x IN collect(n.b) WHERE x = 3) RETURN a":                "[[1]]",
		"WITH *, count(*) AS c WHERE count(*) > 0 RETURN n.b":                                               "[[2] [3] [9]]",
		"RETURN count(*) AS c ORDER BY count(*) + (1 + 2)":                                                  "[[3]]",
		"RETURN DISTINCT n.a ORDER BY -n.a":                                                                 "[[2] [1]]",
		"CYPHER 25 WITH n.a AS a, count(*) AS c WHERE sum(n.b) > 5 RETURN a, c":                             "[[2 1]]",
		"CYPHER 25 WITH n.a AS a, count(*) AS c WHERE sum(n.b) + n.a > 6 RETURN a, c":                       "[[2 1]]",
		"CYPHER 25 WITH n.a AS a, count(*) AS c ORDER BY sum(n.b) DESC WHERE max(n.b) > 1 RETURN a, c":      "[[2 1] [1 2]]",
		"CYPHER 25 WITH n.a AS a, count(*) AS c ORDER BY sum(n.b) DESC LIMIT 1 WHERE max(n.b) > 1 RETURN a": "[[2]]",
		"CYPHER 25 WITH DISTINCT n.a AS a WHERE count(*) > 1 RETURN a":                                      "[[1]]",
		"CYPHER 25 RETURN DISTINCT n.a AS a ORDER BY count(*)":                                              "[[2] [1]]",
		"CYPHER 25 RETURN DISTINCT n.a AS a, count(*) AS c ORDER BY sum(n.b)":                               "[[1 2] [2 1]]",
		"CYPHER 25 WITH n.a AS a GROUP BY a WHERE count(*) > 1 RETURN a":                                    "[[1]]",
		"CYPHER 25 RETURN n.a AS a GROUP BY ALL ORDER BY count(*) DESC":                                     "[[1] [2]]",
		"CYPHER 25 WITH n, count(*) AS c WHERE sum(n.b) > 2 RETURN n.b, c":                                  "[[3 1] [9 1]]",
		"CYPHER 25 WITH *, count(*) AS c GROUP BY n RETURN n.b, c":                                          "[[2 1] [3 1] [9 1]]",
		"CYPHER 25 RETURN * GROUP BY n":                                                                     "[[map[a:1 b:2]] [map[a:1 b:3]] [map[a:2 b:9]]]",
	} {
		version, rest := "", query
		if after, ok := strings.CutPrefix(query, "CYPHER 25 "); ok {
			version, rest = "CYPHER 25 ", after
		}
		if got := fmt.Sprint(run(t, g, version+groupedRows+rest).Rows); got != want {
			t.Errorf("%s: %s, want %s", query, got, want)
		}
	}
	if got := fmt.Sprint(run(t, g, "CYPHER 25 UNWIND [] AS n WITH count(*) AS c WHERE count(*) = 0 AND sum(n) = 0 RETURN c").Rows); got != "[[0]]" {
		t.Errorf("no rows: %s", got)
	}
	if got := fmt.Sprint(run(t, g, "MATCH (n:Person) WITH count(*) AS c WHERE count(*) > 100 RETURN c").Rows); got != "[]" {
		t.Errorf("counted nodes: %s", got)
	}
}

func TestVariablesBeforeAProjectionThatGroups(t *testing.T) {
	const inaccessible = "In a WITH/RETURN with DISTINCT or an aggregation, it is not possible to access variables declared before the WITH/RETURN: n"
	const sameClause = "Aggregation in subclause expression is not allowed to reference variables declared in the same clause: `c`."
	for _, tc := range []struct{ query, message, place string }{
		{"MATCH (n) RETURN n.a AS a, count(*) AS c ORDER BY sum(n.b)", "Illegal aggregation expression(s) in order by: sum(n.b).", "(offset: 50)"},
		{"MATCH (n) RETURN n.a AS a, count(*) + 1 AS c ORDER BY count(*) + 2", "Illegal aggregation expression(s) in order by: count(*).", "(offset: 54)"},
		{"MATCH (n) WITH n.a AS a, sum(n.b) AS c WHERE sum(n.b) > 0 AND count(*) > 0 RETURN c", "Invalid use of aggregating function count(...) in this context", "(offset: 62)"},
		{"MATCH (n) RETURN n.a AS a, count(*) AS c ORDER BY n.b", inaccessible, "(offset: 50)"},
		{"MATCH (n) WITH n.a AS a, count(*) AS c WHERE n.b > 2 RETURN c", inaccessible, "(offset: 45)"},
		{"MATCH (n) RETURN DISTINCT n.a ORDER BY n.b", inaccessible, "(offset: 39)"},
		{"MATCH (n) WITH DISTINCT n.a AS a WHERE n.b > 2 RETURN a", inaccessible, "(offset: 39)"},
		{"MATCH (n) WITH n.a AS a, collect(n) AS c WHERE [x IN c WHERE x.a = n.b] = [] RETURN c", inaccessible, "(offset: 67)"},
		{"CYPHER 25 MATCH (n) RETURN n.a AS a, count(*) AS c GROUP BY a ORDER BY n.b", inaccessible, "(offset: 71)"},
		{"CYPHER 25 MATCH (n) WITH n.a AS a, count(*) AS c WHERE n.b + sum(n.b) > 1 RETURN c", "Aggregation column contains implicit grouping expressions.", "(offset: 55)"},
		{"CYPHER 25 MATCH (n) RETURN count(*) AS c ORDER BY max(c)", sameClause, "(offset: 50)"},
		{"CYPHER 25 MATCH (n) WITH n.a AS a, count(*) AS c WHERE sum(zz) > 1 RETURN c", "Variable `zz` not defined", "(offset: 59)"},
		{"CYPHER 25 MATCH (n) WITH n.a AS a WHERE count(*) > 1 RETURN a", "Illegal aggregation expression(s) in order by: count(*) > 1.", "(offset: 49)"},
	} {
		query, err := Parse(tc.query)
		if err == nil {
			err = AnalyzeQuery(query)
		}
		if err == nil || !strings.HasPrefix(err.Error(), "cypher: "+tc.message) {
			t.Errorf("%s: %v, want %s", tc.query, err, tc.message)
			continue
		}
		if place, _ := ErrorPlace(err, tc.query); !strings.Contains(place, tc.place) {
			t.Errorf("%s: place %q, want %s", tc.query, place, tc.place)
		}
	}
}
