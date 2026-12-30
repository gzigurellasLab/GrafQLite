package cypher

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The accepted types were observed on Neo4j 5.26.31. A string plus a boolean, a
// point or a temporal value is only accepted by Neo4j 2026.11.
func TestOperandTypesAreCheckedBeforeTheQueryRuns(t *testing.T) {
	const (
		lists    = "ListInt ListStr ListAny ListEmpty ListNull"
		temporal = "Date Time LocalTime LocalDateTime DateTime"
	)
	for _, test := range []struct{ expressions, accepted string }{
		{"1 + @|@ + 1|1.5 + @", "Integer Float String " + lists + " Null Any"},
		{"'a' + @|@ + 'a'", "Integer Float String Boolean Point Duration " + temporal + " " + lists + " Null Any"},
		{"{a: 1} + @|n + @|@ + r|p + @", lists + " Null Any"},
		{"date() + @|@ + localtime()", "String Duration " + lists + " Null Any"},
		{"duration('P1D') + @", "String Duration " + temporal + " " + lists + " Null Any"},
		{"1 - @|@ - 1|@ % 2|2 % @|@ ^ 2|2 ^ @|1 / @|duration('P1D') / @|duration('P1D') * @", "Integer Float Null Any"},
		{"date() - @|duration('P1D') - @", "Duration Null Any"},
		{"@ - duration('P1D')", "Duration " + temporal + " Null Any"},
		{"1 * @|@ * n.x|@ / 2", "Integer Float Duration Null Any"},
		{"1 IN @", lists + " Null Any"},
		{"'a' =~ @|@ =~ 'a'|'a' || @|@ || 'a'", "String Null Any"},
		{"[1] || @|@ || [1]", lists + " Null Any"},
		{"-@", "Integer Float Null Any"},
		{"+@", "Integer Float Duration " + temporal + " Null Any"},
	} {
		for expression := range strings.SplitSeq(strings.ReplaceAll(test.expressions, " || ", " CONCAT "), "|") {
			assertAcceptedTypes(t, strings.ReplaceAll(expression, "CONCAT", "||"), strings.Fields(test.accepted))
		}
	}
}

// Whether each function accepts the result of an expression was observed on
// Neo4j 5.26.31. The functions need a string, a node, a list and an integer.
func TestTypesOfExpressions(t *testing.T) {
	functions := map[string]string{"string": "toUpper(@)", "node": "labels(@)", "list": "head(@)", "integer": "left('a', @)"}
	for expression, accepted := range map[string]string{
		"n.x":                                 "string list integer",
		"n['x']":                              "string list integer",
		"n.x[0]":                              "string list integer",
		"n.x + 1":                             "string list integer",
		"n.x + 'a'":                           "string list",
		"n.x + n":                             "list",
		"n.x + true":                          "string list",
		"n.x - 1":                             "integer",
		"n.x * n.y":                           "integer",
		"n.x ^ 2":                             "",
		"1.5 * n.x":                           "",
		"5 / 2":                               "integer",
		"-n.x":                                "integer",
		"null + null":                         "string list integer",
		"1 + [2]":                             "list",
		"(1 + [2])[0]":                        "integer",
		"(n + [n])[0]":                        "node",
		"[1][0]":                              "integer",
		"[1, 1.5][0]":                         "integer",
		"[1, 'a'][0]":                         "string node list integer",
		"[1, null][0]":                        "string node list integer",
		"[n, r][0]":                           "node",
		"[[1], ['a']][0]":                     "list",
		"[1, 2][0..1]":                        "list",
		"{a: 1}.a":                            "string node list integer",
		"n.x IS NULL":                         "",
		"n:Label":                             "",
		"tail([n])[0]":                        "node",
		"reverse(n.x)":                        "string list",
		"head([1])":                           "integer",
		"last([n])":                           "node",
		"max(1)":                              "integer",
		"collect(n)[0]":                       "node",
		"abs(n.x)":                            "integer",
		"coalesce(1, 'a')":                    "string integer",
		"coalesce(n, 1)":                      "node integer",
		"coalesce(1, null)":                   "string node list integer",
		"CASE WHEN true THEN 1 END":           "integer",
		"CASE WHEN true THEN 1 ELSE null END": "string node list integer",
		"CASE WHEN true THEN n ELSE 'a' END":  "string node",
		"[x IN [n]][0]":                       "node",
		"[x IN [1] | n][0]":                   "node",
		"any(x IN [1] WHERE true)":            "",
		"COLLECT { MATCH (m) RETURN m }":      "list",
	} {
		for name, function := range functions {
			query := "MATCH (n:Nope)-[r]->() RETURN " + strings.Replace(function, "@", expression, 1) + " AS result"
			_, err := Exec(graph.New(), mustParse(t, query))
			var syntax *SyntaxError
			if want := strings.Contains(accepted, name); want && err != nil && errors.As(err, &syntax) || !want && !errors.As(err, &syntax) {
				t.Errorf("%s: %v", query, err)
			}
		}
	}
}

// The types of a chain of operations must not be inferred again at each level.
func TestLongChainOfOperationsIsCheckedQuickly(t *testing.T) {
	query := mustParse(t, "MATCH (n:Nope) RETURN "+strings.Repeat("n.x + ", 5000)+"1 AS sum")
	start := time.Now()
	if _, err := Exec(graph.New(), query); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Errorf("took %s", elapsed)
	}
}
