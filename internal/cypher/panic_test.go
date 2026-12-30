package cypher

import (
	"errors"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func registerPanickingFunction(t *testing.T) {
	t.Helper()
	err := RegisterUserFunction("test.panics", "", "test.panics() :: INTEGER", "", 0, 0, nil, func([]any) (any, error) {
		return []int{}[len(t.Name())], nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { UnregisterUserFunction("test.panics") })
}

func TestPanicBecomesAnErrorOfTheQuery(t *testing.T) {
	registerPanickingFunction(t)
	for _, query := range []string{
		"RETURN test.panics()",
		"CREATE (:A) WITH 1 AS x RETURN test.panics()",
		"CALL { RETURN test.panics() AS x } RETURN x",
		"UNWIND [1, 2] AS i CALL (i) { CREATE (:A) RETURN test.panics() AS x } IN TRANSACTIONS OF 1 ROW RETURN x",
		"UNWIND [1, 2] AS i CALL (i) { CREATE (:A) RETURN test.panics() AS x } IN 2 CONCURRENT TRANSACTIONS OF 1 ROW RETURN x",
	} {
		_, err := Exec(graph.New(), mustParse(t, query))
		var internal *InternalError
		if !errors.As(err, &internal) {
			t.Errorf("%s: error %v, want an InternalError", query, err)
		}
	}
}

func TestDeepExpressionsAreRejected(t *testing.T) {
	const deep = 2 * maxQueryDepth
	for name, expression := range map[string]string{
		"parentheses": strings.Repeat("(", deep) + "1" + strings.Repeat(")", deep),
		"lists":       strings.Repeat("[", deep) + strings.Repeat("]", deep),
		"maps":        strings.Repeat("{a: ", deep) + "1" + strings.Repeat("}", deep),
		"calls":       strings.Repeat("abs(", deep) + "1" + strings.Repeat(")", deep),
		"NOT":         strings.Repeat("NOT ", deep) + "true",
		"minus":       strings.Repeat("-", deep) + "1",
		"sum":         "1" + strings.Repeat(" + 1", deep),
		"product":     "1" + strings.Repeat(" * 1", deep),
		"power":       "1" + strings.Repeat(" ^ 1", deep),
		"OR":          "true" + strings.Repeat(" OR true", deep),
		"XOR":         "true" + strings.Repeat(" XOR true", deep),
		"AND":         "true" + strings.Repeat(" AND true", deep),
		"comparisons": "1" + strings.Repeat(" = 1", deep),
		"IN":          "1" + strings.Repeat(" IN 1", deep),
		"properties":  "null" + strings.Repeat(".a", deep),
		"indexes":     "[]" + strings.Repeat("[0..1]", deep),
		"CASE":        strings.Repeat("CASE WHEN true THEN ", deep) + "1" + strings.Repeat(" END", deep),
		"subqueries":  strings.Repeat("EXISTS { RETURN ", deep) + "1 AS x" + strings.Repeat(" }", deep),
		"labels":      "null:" + strings.Repeat("(", deep) + "A" + strings.Repeat(")", deep),
		"no labels":   "null:" + strings.Repeat("!", deep) + "A",
		"some labels": "null:A" + strings.Repeat("|A", deep),
		"all labels":  "null:A" + strings.Repeat("&A", deep),
	} {
		if _, err := Parse("RETURN " + expression + " AS x"); err == nil || !strings.Contains(err.Error(), "too deep") {
			t.Errorf("%s: error %.200v, want too deep", name, err)
		}
	}
	for name, query := range map[string]string{
		"calls":      strings.Repeat("CALL { ", deep) + "RETURN 1 AS x" + strings.Repeat(" }", deep),
		"quantified": "MATCH " + strings.Repeat("(", deep) + "()--()" + strings.Repeat(")+", deep) + " RETURN 1",
	} {
		if _, err := Parse(query); err == nil || !strings.Contains(err.Error(), "too deep") {
			t.Errorf("%s: error %.200v, want too deep", name, err)
		}
	}
}

func TestLongExpressionsAreAccepted(t *testing.T) {
	const long = 5_000
	for name, query := range map[string]string{
		"parentheses": "RETURN " + strings.Repeat("(", long) + "true" + strings.Repeat(")", long),
		"OR":          "WITH 1 AS a RETURN a = 0" + strings.Repeat(" OR a = 1", long),
		"list":        "RETURN size([1" + strings.Repeat(", 1 + 1", 100*long) + "]) > 0",
	} {
		result, err := Exec(graph.New(), mustParse(t, query))
		if err != nil || result.Rows[0][0] != true {
			t.Errorf("%s: %.200v", name, err)
		}
	}
}

func TestSubstringWithNegativeLength(t *testing.T) {
	for _, call := range []string{"substring('abc', 1, -1)", "substring('abc', 0, -9223372036854775808)"} {
		_, err := Exec(graph.New(), mustParse(t, "RETURN "+call))
		var internal *InternalError
		if err == nil || errors.As(err, &internal) {
			t.Errorf("%s: error %v, want an ordinary error", call, err)
		}
	}
	result, err := Exec(graph.New(), mustParse(t, "RETURN substring('abc', 1, 9223372036854775807)"))
	if err != nil || result.Rows[0][0] != "bc" {
		t.Errorf("substring with the largest length = %v, %v", result, err)
	}
}
