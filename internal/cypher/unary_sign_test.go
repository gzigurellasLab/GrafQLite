package cypher

import (
	"reflect"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The expected values come from Neo4j 5.26 and 2026.11.
func TestUnarySigns(t *testing.T) {
	for expression, want := range map[string]any{
		"+1":                                 int64(1),
		"+-1":                                int64(-1),
		"--1.5":                              1.5,
		"1 + +1":                             int64(2),
		"1 ++1":                              int64(2),
		"2---1":                              int64(1),
		"x+ +x":                              int64(10),
		"+(x)":                               int64(5),
		"-(-(-1))":                           int64(-1),
		"2^+1":                               2.0,
		"-5 ^ +2":                            25.0,
		"+null":                              nil,
		"'a' + +1":                           "a1",
		"[1,2,3][+1]":                        int64(2),
		"[1,2,3][1..+2]":                     []any{int64(2)},
		"+n.name":                            "Ada", // only the sign - checks the value
		"+duration('P1D') = duration('P1D')": true,
		"CASE x WHEN +5 THEN 1 END":          int64(1),
	} {
		result, err := Exec(graph.New(), mustParse(t, "CREATE (n {name: 'Ada'}) WITH n, 5 AS x RETURN "+expression+" LIMIT +1"))
		if err != nil {
			t.Errorf("%s: %v", expression, err)
		} else if got := result.Rows[0][0]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %#v, want %#v", expression, got, want)
		}
	}
	for expression, want := range map[string]string{
		"++1":              "expected an expression",
		"-+1":              "expected an expression",
		"- - -1":           "expected a number",
		"--x":              "expected a number",
		"+-INF":            "expected a number",
		"+'a'":             "Type mismatch: expected Float or Integer but was String",
		"-'a'":             "Type mismatch: expected Float or Integer but was String",
		"-n":               "Type mismatch: expected Float or Integer but was Node",
		"-n.name":          "Cannot subtract `String` from `Long`",
		"-true":            "Type mismatch: expected Float or Integer but was Boolean",
		"+[1]":             "Type mismatch: expected Float or Integer but was List<Integer>",
		"-{a: 1}":          "Type mismatch: expected Float or Integer but was Map",
		"-duration('P1D')": "Type mismatch: expected Float or Integer but was Duration",
	} {
		query, err := Parse("CREATE (n {name: 'Ada'}) WITH n, 5 AS x RETURN " + expression)
		if err == nil {
			_, err = Exec(graph.New(), query)
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", expression, err, want)
		}
	}
}
