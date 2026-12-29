package cypher

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The expected values come from Neo4j 5.26.
func TestDistinctAndGroupingKeepTypesApart(t *testing.T) {
	count := func(list string) string { return "UNWIND " + list + " AS x RETURN count(DISTINCT x)" }
	for query, want := range map[string]string{
		count("[1, 1.0, '1', true, 'true', null, 'null']"):                                          "[[5]]",
		count("[[1, 2], ['1', '2'], ['1,2'], '[1 2]', [1, '2'], [[1], 2]]"):                         "[[6]]",
		count("[{a: 1}, {a: 1.0}, {a: '1'}, 'map[a:1]', {a: 1, b: null}]"):                          "[[4]]",
		count("[date('2020-01-01'), '2020-01-01', localdatetime('2020-01-01T00:00')]"):              "[[3]]",
		count("[point({x: 1, y: 2}), point({x: 1.0, y: 2.0}), point({latitude: 2, longitude: 1})]"): "[[2]]",
		count("[duration('P1D'), duration('PT24H'), duration('PT1440M')]"):                          "[[2]]",
		count("[datetime('2020-01-01T00:00Z'), datetime('2020-01-01T01:00+01:00')]"):                "[[2]]",
		count("[0.0, -0.0, 0]"):                                                                                    "[[1]]",
		count("[0.0 / 0.0, 0.0 / 0.0]"):                                                                            "[[2]]",
		count("[9007199254740993, 9007199254740992, 9007199254740992.0]"):                                          "[[2]]",
		"UNWIND [1.0, 1] AS x RETURN DISTINCT x":                                                                   "[[1]]",
		"UNWIND [1.5, 1.5, 2] AS x RETURN x, count(*)":                                                             "[[1.5 2] [2 1]]",
		"UNWIND [true, 1, 'true'] AS x RETURN x, count(*)":                                                         "[[true 1] [1 1] [true 1]]",
		"UNWIND ['a|b', 'a'] AS x UNWIND ['c', 'b|c'] AS y WITH DISTINCT x, y RETURN count(*)":                     "[[4]]",
		"UNWIND ['a|b', 'a'] AS x UNWIND ['c', 'b|c'] AS y WITH x, y, count(*) AS c RETURN count(*)":               "[[4]]",
		"RETURN 1 AS x UNION RETURN '1' AS x UNION RETURN 1.0 AS x":                                                "[[1] [1]]",
		"CREATE (n) WITH n UNWIND [n, id(n), 'node(' + id(n) + ')'] AS x RETURN count(DISTINCT x)":                 "[[3]]",
		"CREATE (n) WITH n UNWIND [[n], [n]] AS x RETURN count(DISTINCT x)":                                        "[[1]]",
		"CREATE ()-[:R]->() WITH 1 AS one MATCH p = ()-->() UNWIND [p, p, nodes(p)] AS x RETURN count(DISTINCT x)": "[[2]]",
	} {
		result, err := Exec(graph.New(), mustParse(t, query))
		if err != nil {
			t.Errorf("%s: %v", query, err)
		} else if got := fmt.Sprint(result.Rows); got != want {
			t.Errorf("%s = %s, want %s", query, got, want)
		}
	}
	// A group keeps the value that it saw first.
	result, err := Exec(graph.New(), mustParse(t, "UNWIND [1.0, 1] AS x RETURN x, count(*)"))
	if err != nil {
		t.Fatal(err)
	}
	if _, float := result.Rows[0][0].(float64); !float {
		t.Errorf("the group key is %T, want the float that came first", result.Rows[0][0])
	}
}
