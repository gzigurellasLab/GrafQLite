package cypher

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// Each list is in the order of Neo4j 5.26.
func TestOrderByOfValuesWithoutRelationalOrder(t *testing.T) {
	for name, values := range map[string][]string{
		"types": {
			"{a: 1}", "[1]", "point({x: 1, y: 1})", "datetime('2020-01-01T00:00Z')",
			"localdatetime('2020-01-01T00:00')", "date('2020-01-01')", "time('00:00Z')",
			"localtime('00:00')", "duration('P1D')", "'a'", "true", "1", "1.5", "null",
		},
		"durations": {
			"duration('P-1D')", "duration('PT1H')", "duration('PT24H')", "duration('P1D')",
			"duration('PT25H')", "duration('P1DT1H')", "duration('P30D')", "duration('PT730H29M6S')",
			"duration('P30DT10H29M6S')", "duration('P1M')", "duration('P1MT0.000000001S')",
			"duration('P31D')", "duration('P1Y')",
		},
		"points": {
			"point({longitude: 9, latitude: 1})", "point({longitude: 0, latitude: 0, height: 1})",
			"point({x: -1, y: 9})", "point({x: 1, y: 1})", "point({x: 1, y: 2})", "point({x: 3, y: 1})",
			"point({x: 0, y: 0, z: 0, srid: 9157})",
		},
		"maps": {
			"{}", "{a: 'x'}", "{a: 0}", "{a: 1}", "{a: 1.5}", "{a: null}", "{b: 1}", "{c: 0}",
			"{b: 0, a: 0}", "{a: 1, b: 9}", "{a: 2, b: 0}", "{a: 1, c: 0}",
		},
		"lists": {"[duration('P1D')]", "[duration('P1D'), 1]", "[duration('P2D')]"},
	} {
		// Start from the reverse order, so a stable sort cannot hide equal keys.
		source := ""
		for i := len(values) - 1; i >= 0; i-- {
			source += fmt.Sprintf(", [%d, %s]", i, values[i])
		}
		result, err := Exec(graph.New(), mustParse(t, "UNWIND ["+source[2:]+"] AS pair WITH pair[0] AS i, pair[1] AS v ORDER BY v RETURN i"))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		for i, row := range result.Rows {
			if row[0] != int64(i) {
				t.Errorf("%s: position %d has %s", name, i, values[row[0].(int64)])
			}
		}
	}
}

func TestMinAndMaxOfValuesWithoutRelationalOrder(t *testing.T) {
	for list, want := range map[string]string{
		"[duration('P1M'), duration('P30D'), duration('P31D')]": "[[P30D P31D]]",
		"[date('2020-01-01'), 'a', duration('P1D')]":            "[[2020-01-01 a]]",
	} {
		result, err := Exec(graph.New(), mustParse(t, "UNWIND "+list+" AS x RETURN toString(min(x)), toString(max(x))"))
		if err != nil {
			t.Errorf("%s: %v", list, err)
		} else if got := fmt.Sprint(result.Rows); got != want {
			t.Errorf("min and max of %s = %s, want %s", list, got, want)
		}
	}
}

func TestPathsHaveAnOrder(t *testing.T) {
	query := "CREATE (a {k: 1})-[:R]->(b {k: 2})-[:R]->(c {k: 3}) WITH 1 AS one MATCH p = ()-[*0..2]->() " +
		"WITH p ORDER BY p RETURN collect(reduce(s = '', n IN nodes(p) | s + n.k))"
	result, err := Exec(graph.New(), mustParse(t, query))
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(result.Rows); got != "[[[1 12 123 2 23 3]]]" {
		t.Errorf("paths in order = %s", got)
	}
}

// Durations and points can only be equal or not, so other comparisons are null.
func TestRelationalOperatorsOfDurationsPointsAndMaps(t *testing.T) {
	const (
		day, day2     = "duration('P1D')", "duration('P2D')"
		point, point2 = "point({x: 1, y: 2})", "point({x: 3, y: 4})"
	)
	for pair, want := range map[[2]string]string{
		{day, day2}:                            "[<nil> <nil> <nil> <nil>]",
		{day, day}:                             "[<nil> true <nil> true]",
		{day, "duration('PT24H')"}:             "[<nil> <nil> <nil> <nil>]",
		{point, point2}:                        "[<nil> <nil> <nil> <nil>]",
		{point, point}:                         "[<nil> true <nil> true]",
		{"[" + day + "]", "[" + day2 + "]"}:    "[<nil> <nil> <nil> <nil>]",
		{"[" + day + "]", "[" + day + "]"}:     "[false true false true]",
		{"[" + point + "]", "[" + point + "]"}: "[false true false true]",
		{"[" + day + "]", "[" + day + ", 1]"}:  "[true true false false]",
		{"{a: 1}", "{a: 2}"}:                   "[true true false false]",
		{"{a: 1}", "{a: 1}"}:                   "[false true false true]",
		{"{b: 1}", "{a: 1, c: 1}"}:             "[true true false false]",
		{"{a: 1, c: 0}", "{a: 2, b: 0}"}:       "[false false true true]",
		{"{a: 1, b: null}", "{a: 2, b: 1}"}:    "[true true false false]",
		{"{a: null}", "{a: 1}"}:                "[<nil> <nil> <nil> <nil>]",
		{"{a: 'x'}", "{a: 1}"}:                 "[<nil> <nil> <nil> <nil>]",
		{"[0.0 / 0.0]", "[1]"}:                 "[<nil> <nil> <nil> <nil>]",
		{"[1, 0.0 / 0.0]", "[2, 1]"}:           "[true true false false]",
		{"0.0 / 0.0", "1"}:                     "[false false false false]",
	} {
		query := "WITH " + pair[0] + " AS a, " + pair[1] + " AS b RETURN a < b, a <= b, a > b, a >= b"
		result, err := Exec(graph.New(), mustParse(t, query))
		if err != nil {
			t.Errorf("%s: %v", query, err)
		} else if got := fmt.Sprint(result.Rows[0]); got != want {
			t.Errorf("%s = %s, want %s", query, got, want)
		}
	}
}
