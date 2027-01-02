package cypher

import (
	"fmt"
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// A query with IN on a long list must not compare each value with each element.
func TestLongListsOfInAreFast(t *testing.T) {
	g, _ := ringGraph(t, 20_000)
	params := map[string]any{"ids": run(t, g, "RETURN range(1, 20000) AS l").Rows[0][0]}
	for _, query := range []string{
		"MATCH (a:A) WHERE a.id IN range(1, 20000) RETURN count(a)",
		"MATCH (a:A) WHERE a.id IN $ids RETURN count(a)",
		"WITH range(1, 20000) AS ids MATCH (a:A) WHERE a.id IN ids RETURN count(a)",
		"MATCH (a:A) WHERE a.id > 1 WITH collect(a) AS l MATCH (a:A) WHERE a IN l RETURN count(a) + 1",
		"MATCH (a:A)-[r]->() WHERE a.id > 1 WITH collect(r) AS l MATCH ()-[r]->() WHERE r IN l RETURN count(r) + 1",
		"MATCH (a:A) WHERE a.w IN range(1, 20000) OR a.id IN $ids RETURN count(a)",
		"MATCH (a:A) WITH collect(a.id) AS ids MATCH (a:A) WHERE NOT a.id + 1 IN ids WITH count(a) AS n RETURN n + 19998",
	} {
		started := time.Now()
		if rows := fmt.Sprint(runP(t, g, query, params).Rows); rows != "[[19999]]" {
			t.Errorf("%s: %s", query, rows)
		}
		if took := time.Since(started); took > 2*time.Second {
			t.Errorf("%s took %s", query, took)
		}
	}
}

func TestListSetFindsWhatTheListContains(t *testing.T) {
	values := []any{nil, true, false, "a", "1", int64(1), 1.0, 1.5, int64(math.MaxInt64), float64(math.MaxInt64), int64(math.MaxInt64 - 1),
		math.NaN(), math.Inf(1), -0.0, int64(0), []any{int64(1)}, []any{nil}, []any{1.0}, map[string]any{"a": int64(1)}, map[string]any{"a": nil},
		&graph.Node{ID: 1}, &graph.Node{ID: 1}, &graph.Node{ID: 2}, &graph.Relationship{ID: 1}, &graph.Relationship{ID: 2}}
	for range 300 {
		list := make([]any, rand.IntN(6))
		for i := range list {
			list[i] = values[rand.IntN(len(values))]
		}
		set := newListSet(list)
		for _, value := range values {
			if got, want := set.contains(value), listContains(list, value); got != want {
				t.Fatalf("%v IN %v = %v, want %v", value, list, got, want)
			}
		}
	}
}

// An index finds what a value allows that does not depend on the pattern.
func TestIndexesFindComputedValues(t *testing.T) {
	g, engine := ringGraph(t, 5000)
	for condition, want := range map[string]string{
		"a.id IN range(1, 3)":                             "[[3]]",
		"a.id = size('abc')":                              "[[1]]",
		"a.id = date('2020-01-01').year":                  "[[1]]",
		"a.id = CASE WHEN true THEN 1 ELSE 2 END":         "[[1]]",
		"a.id IN [x IN [1, 2] | x + 1]":                   "[[2]]",
		"a.id = {a: 1}.a":                                 "[[1]]",
		"a.id > head([4990])":                             "[[9]]",
		"a.id IN [s IN split('1,2', ',') | toInteger(s)]": "[[2]]",
	} {
		query := "MATCH (a:A) WHERE " + condition + " RETURN count(a)"
		run(t, g, query)
		engine.reads = 0
		if rows := fmt.Sprint(run(t, g, query).Rows); rows != want {
			t.Errorf("%s: %s, want %s", condition, rows, want)
		}
		if engine.reads > 100 {
			t.Errorf("%s reads %d elements", condition, engine.reads)
		}
	}
	// A random value is another one for each node.
	if rows := run(t, g, "MATCH (a:A) WHERE a.group = toInteger(RAND() * 7) RETURN count(a) > 100").Rows; rows[0][0] != true {
		t.Error("one random value is used for all nodes")
	}
}
