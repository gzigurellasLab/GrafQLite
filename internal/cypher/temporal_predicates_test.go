package cypher

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestTemporalOrderPredicates(t *testing.T) {
	const (
		earlier = "[true false false true false true false true]"
		later   = "[false true true false false true false true]"
		equal   = "[false true false true true false true false]"
		instant = "[false true false true true false false true]" // in another time zone
		other   = "[<nil> <nil> <nil> <nil> false true false true]"
		null    = "[<nil> <nil> <nil> <nil> <nil> <nil> <nil> <nil>]"
	)
	for _, tc := range []struct{ left, right, want string }{
		{"date('2020-01-01')", "date('2020-01-02')", earlier},
		{"date('2020-01-02')", "date('2020-01-01')", later},
		{"date('2020-01-01')", "date('2020-01-01')", equal},
		{"localtime('10:00')", "localtime('11:00')", earlier},
		{"localdatetime('2020-01-01T10:00')", "localdatetime('2020-01-01T09:00')", later},
		{"time('10:00Z')", "time('10:30+01:00')", later},
		{"time('10:00Z')", "time('11:00+01:00')", instant},
		{"time('10:00Z')", "time('10:00+00:00')", equal},
		{"datetime('2020-01-01T10:00Z')", "datetime('2020-01-01T11:30+01:00')", earlier},
		{"datetime('2020-01-01T10:00Z')", "datetime('2020-01-01T11:00+01:00')", instant},
		{"datetime('2020-01-01T11:00[Europe/Berlin]')", "datetime('2020-01-01T11:00+01:00')", instant},
		{"date('2020-01-01')", "datetime('2020-01-02T10:00Z')", other},
		{"duration('P1D')", "duration('P1D')", other},
		{"1", "2", other},
		{"'a'", "date('2020-01-01')", other},
		{"null", "date('2020-01-01')", null},
		{"1", "null", null},
	} {
		query := "CYPHER 25 WITH " + tc.left + " AS a, " + tc.right + " AS b RETURN [a IS BEFORE b, a IS NOT BEFORE b, a IS AFTER b, a IS NOT AFTER b, " +
			"a IS SAME INSTANT b, a IS NOT SAME INSTANT b, a IS SAME REPRESENTATION b, a IS NOT SAME REPRESENTATION b]"
		if got := fmt.Sprint(run(t, graph.New(), query).Rows[0][0]); got != tc.want {
			t.Errorf("%s and %s: %s, want %s", tc.left, tc.right, got, tc.want)
		}
	}
	g := graph.New()
	run(t, g, "CREATE (:A {id: 1}), (:BEFORE {id: 2}), (:SAME {id: 3})")
	for query, want := range map[string]string{
		"WITH date('2020-01-01') AS a RETURN a IS BEFORE a + duration('P1D')":                                                        "true",
		"WITH date('2020-01-01') AS a RETURN a - duration('P1D') IS BEFORE a = true":                                                 "true",
		"WITH date('2020-01-01') AS a RETURN CASE a WHEN IS AFTER a THEN 1 WHEN IS NOT BEFORE a THEN 2 END":                          "2",
		"RETURN CASE time('10:00Z') WHEN IS SAME REPRESENTATION time('11:00+01:00'), IS SAME INSTANT time('11:00+01:00') THEN 1 END": "1",
		"RETURN CASE null WHEN IS NOT SAME INSTANT 1 THEN 1 ELSE 2 END":                                                              "2",
		"RETURN size([x IN ['2020-01-01', '2020-01-03'] WHERE date(x) IS NOT AFTER date('2020-01-02')])":                             "1",
		"MATCH (n) WHERE n IS BEFORE RETURN n.id":                                                                                    "2",
		"MATCH (n) WHERE n IS NOT BEFORE AND n IS SAME RETURN n.id":                                                                  "3",
		"MATCH (n IS BEFORE) RETURN n.id":                                                                                            "2",
		"MATCH (n) WHERE n IS BEFORE|A RETURN sum(n.id)":                                                                             "3",
	} {
		result := run(t, g, "CYPHER 25 "+query)
		if got := fmt.Sprint(result.Rows[0][0]); got != want {
			t.Errorf("%s: %s, want %s", query, got, want)
		}
	}
	runErr(t, g, "CYPHER 5 RETURN date('2020-01-01') IS BEFORE date('2020-01-02')")
	runErr(t, g, "CYPHER 25 RETURN 1 IS SAME INSTANT")
}
