package cypher

import (
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestCallScopeClauseAllowsAllSpecificOrNoImports(t *testing.T) {
	for _, test := range []struct {
		query string
		want  [][]any
	}{
		{`CYPHER 25 UNWIND [{x: 7, y: 9}] AS row CALL (*) { RETURN row.x AS value } RETURN value`, [][]any{{int64(7)}}},
		{`CYPHER 25 UNWIND [{x: 7, y: 9}] AS row CALL (row) { RETURN row.x AS value } RETURN value`, [][]any{{int64(7)}}},
		{`CYPHER 25 UNWIND [{x: 7, y: 9}] AS row CALL () { RETURN 42 AS value } RETURN value`, [][]any{{int64(42)}}},
	} {
		result, err := Exec(graph.New(), mustParse(t, test.query))
		if err != nil {
			t.Errorf("execute valid scope query %q: %v", test.query, err)
			continue
		}
		if !reflect.DeepEqual(result.Rows, test.want) {
			t.Errorf("scope query %q returned %#v, want %#v", test.query, result.Rows, test.want)
		}
	}
}

func TestCallScopeClauseRejectsMixedWildcardAndDuplicateImports(t *testing.T) {
	for _, query := range []string{
		`CYPHER 25 CALL (*, x) { RETURN 1 AS value } RETURN value`,
		`CYPHER 25 CALL (x, *) { RETURN 1 AS value } RETURN value`,
	} {
		if _, err := Parse(query); err == nil {
			t.Errorf("Parse(%q) unexpectedly accepted an invalid scope clause", query)
		}
	}
	result, err := Exec(graph.New(), mustParse(t, `CYPHER 25 UNWIND [1] AS x CALL (x) { RETURN x AS value } RETURN value`))
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{int64(1)}}) {
		t.Fatalf("specific scope import result=%#v err=%v", result, err)
	}
	for _, query := range []string{
		`CYPHER 25 UNWIND [1] AS x CALL (*) { WITH 2 AS x RETURN x AS value } RETURN value`,
		`CYPHER 25 UNWIND [1] AS x CALL (x) { WITH 2 AS x RETURN x AS value } RETURN value`,
	} {
		if _, err := Exec(graph.New(), mustParse(t, query)); err == nil {
			t.Errorf("scope-clause import was redeclared: %s", query)
		}
	}
}

func TestLegacyCallSubqueryImportsOnlyThroughInitialWith(t *testing.T) {
	for _, query := range []string{
		`CYPHER 25 UNWIND [1] AS x CALL { RETURN x AS value } RETURN value`,
		`UNWIND [1] AS x CALL { RETURN x AS value } RETURN value`,
		`UNWIND [1] AS x UNWIND [2] AS y CALL { WITH x RETURN y AS value } RETURN value`,
	} {
		if _, err := Exec(graph.New(), mustParse(t, query)); err == nil {
			t.Errorf("legacy CALL subquery implicitly captured outer variable: %s", query)
		}
	}
	for _, query := range []string{
		`CYPHER 25 UNWIND [1] AS x CALL { WITH x RETURN x AS value } RETURN value`,
		`UNWIND [1] AS x CALL { WITH x RETURN x AS value } RETURN value`,
	} {
		result, err := Exec(graph.New(), mustParse(t, query))
		if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{int64(1)}}) {
			t.Errorf("legacy importing WITH query %q returned %#v, err=%v", query, result, err)
		}
	}
}

func TestLegacyCallImportingWithRejectsNonReferenceProjection(t *testing.T) {
	for _, query := range []string{
		`UNWIND [1] AS x CALL { WITH x AS y RETURN y AS value } RETURN value`,
		`UNWIND [1] AS x CALL { WITH x + 1 AS y RETURN y AS value } RETURN value`,
		`UNWIND [1] AS x CALL { WITH DISTINCT x RETURN x AS value } RETURN value`,
		`UNWIND [1] AS x CALL { WITH x WHERE x > 0 RETURN x AS value } RETURN value`,
		`UNWIND [1] AS x CALL { WITH x ORDER BY x RETURN x AS value } RETURN value`,
		`UNWIND [1] AS x CALL { WITH x SKIP 1 RETURN x AS value } RETURN value`,
		`UNWIND [1] AS x CALL { WITH x LIMIT 1 RETURN x AS value } RETURN value`,
		`UNWIND [1] AS x CALL { WITH * LIMIT 1 RETURN x AS value } RETURN value`,
		`UNWIND [1] AS x CALL { WITH * WHERE true RETURN 1 AS value } RETURN value`,
	} {
		queryAST, err := Parse(query)
		if err != nil {
			t.Errorf("Parse(%q): %v", query, err)
			continue
		}
		if err := AnalyzeQuery(queryAST); err == nil {
			t.Errorf("AnalyzeQuery(%q) unexpectedly accepted an invalid importing WITH", query)
		}
	}
	// A leading WITH over parameters/local expressions is an ordinary WITH,
	// not a legacy import clause, and must remain legal.
	if err := AnalyzeQueryWithInitialVariables(mustParse(t, `CALL { WITH $label AS label RETURN label AS value } RETURN value`), nil); err != nil {
		t.Fatalf("local parameter projection in CALL subquery: %v", err)
	}
}

func TestCallScopeExplainArgumentIdentifiersMatchImportedVariables(t *testing.T) {
	for _, test := range []struct {
		query string
		want  []any
	}{
		{`EXPLAIN CYPHER 25 UNWIND [1] AS x CALL (*) { RETURN x AS value } RETURN value`, []any{"x"}},
		{`EXPLAIN UNWIND [1] AS x CALL { WITH x RETURN x AS value } RETURN value`, []any{"x"}},
		{`EXPLAIN UNWIND [1] AS x CALL { RETURN 42 AS value } RETURN value`, []any{}},
	} {
		result, err := Exec(graph.New(), mustParse(t, test.query))
		if err != nil {
			t.Fatalf("EXPLAIN %q: %v", test.query, err)
		}
		apply := findPlanOperatorByType(result.Plan, "Apply")
		if apply == nil {
			t.Fatalf("EXPLAIN %q has no Apply operator: %#v", test.query, result.Plan)
		}
		children, _ := apply["children"].([]any)
		if len(children) != 2 {
			t.Fatalf("EXPLAIN %q Apply children = %#v", test.query, children)
		}
		right, _ := children[1].(map[string]any)
		argument := findPlanOperatorByType(right, "Argument")
		if argument == nil || !reflect.DeepEqual(argument["identifiers"], test.want) {
			t.Errorf("EXPLAIN %q correlated identifiers = %#v, want %#v", test.query, argument, test.want)
		}
	}
}
