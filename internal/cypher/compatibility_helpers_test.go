package cypher

import (
	"fmt"
	"math"
	"math/big"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agentable/go-intl/datetimeformat"
	"github.com/agentable/go-intl/locale"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestGraphNameHelpersAndBTrim(t *testing.T) {
	ctx := &EvalCtx{
		graphNames:      []any{"neo4j", "analytics"},
		graphProperties: map[string]any{"analytics": map[string]any{"region": "eu"}},
	}
	names, err := fnGraphNames(ctx, nil)
	if err != nil || !reflect.DeepEqual(names, []any{"neo4j", "analytics"}) {
		t.Fatalf("graph.names() = %#v, %v", names, err)
	}
	properties, err := fnGraphPropertiesByName(ctx, []any{"ANALYTICS"})
	if err != nil || !reflect.DeepEqual(properties, map[string]any{"region": "eu"}) {
		t.Fatalf("graph.propertiesByName() = %#v, %v", properties, err)
	}
	missing, err := fnGraphPropertiesByName(ctx, []any{"neo4j"})
	if err != nil || !reflect.DeepEqual(missing, map[string]any{}) {
		t.Fatalf("graph.propertiesByName() without properties = %#v, %v", missing, err)
	}
	if value, err := fnGraphPropertiesByName(ctx, []any{"outside"}); err != nil || value != nil {
		t.Fatalf("graph.propertiesByName() outside scope = %#v, %v", value, err)
	}
	if value, err := fnGraphPropertiesByName(ctx, []any{nil}); err != nil || value != nil {
		t.Fatalf("graph.propertiesByName(null) = %#v, %v", value, err)
	}
	if got, err := fnBTrim([]any{" \t value \n"}); err != nil || got != "value" {
		t.Errorf("btrim whitespace = %#v, %v", got, err)
	}
	if got, err := fnBTrim([]any{"xxvalueyy", "xy"}); err != nil || got != "value" {
		t.Errorf("btrim custom chars = %#v, %v", got, err)
	}
	if got, err := fnBTrim([]any{nil}); err != nil || got != nil {
		t.Errorf("btrim(null) = %#v, %v", got, err)
	}
	for _, args := range [][]any{{}, {"x", "a", "b"}, {3}, {"x", 2}} {
		if _, err := fnBTrim(args); err == nil {
			t.Errorf("btrim(%#v) unexpectedly succeeded", args)
		}
	}
	if _, err := fnGraphNames(ctx, []any{"unexpected"}); err == nil {
		t.Error("graph.names() accepted arguments")
	}
}

func TestCypherCompatibilityHelperEdges(t *testing.T) {
	for input, want := range map[int]string{1: "st", 2: "nd", 3: "rd", 4: "th", 11: "th", 12: "th", 13: "th", 21: "st", -1: "th"} {
		if got := ordinalSuffix(input); got != want {
			t.Errorf("ordinalSuffix(%d) = %q, want %q", input, got, want)
		}
	}
	valid := []any{nil, true, int64(1), 1.5, "x", DateValue{}, DateTimeValue{}, LocalDateTimeValue{}, TimeValue{}, LocalTimeValue{}, DurationValue{}, PointValue{}, UUIDValue{}, graph.Float32List{1, 2}, []any{int64(1), int64(2)}}
	for _, value := range valid {
		if !matchesCypherPropertyValue(value) {
			t.Errorf("matchesCypherPropertyValue(%T) = false", value)
		}
	}
	for _, value := range []any{map[string]any{}, []any{map[string]any{}}, []any{int64(1), "two"}, []any{int64(1), nil}, []any{[]any{int64(1)}}, []int{1}} {
		if matchesCypherPropertyValue(value) {
			t.Errorf("matchesCypherPropertyValue(%T) = true", value)
		}
	}

	firstNode := &graph.Node{ID: 1}
	secondNode := &graph.Node{ID: 2}
	firstRel := &graph.Relationship{ID: 7}
	if !sameEntity(firstNode, &graph.Node{ID: 1}) || sameEntity(firstNode, secondNode) || sameEntity(firstNode, firstRel) || sameEntity((*graph.Node)(nil), firstNode) {
		t.Error("sameEntity node cases are incorrect")
	}
	if !sameEntity(firstRel, &graph.Relationship{ID: 7}) || sameEntity(firstRel, &graph.Relationship{ID: 8}) || sameEntity(firstRel, firstNode) || sameEntity((*graph.Relationship)(nil), firstRel) || sameEntity("node", "node") {
		t.Error("sameEntity relationship/default cases are incorrect")
	}
}

func TestHasLoadCSVFindsNestedSources(t *testing.T) {
	load := LoadCSVClause{URL: LitExpr{Val: "file:///tmp/input.csv"}, As: "row"}
	cases := []struct {
		name  string
		query *Query
		want  bool
	}{
		{name: "nil query"},
		{name: "ordinary query", query: &Query{Clauses: []Clause{ReturnClause{}}}},
		{name: "top-level source", query: &Query{Clauses: []Clause{load}}, want: true},
		{name: "subquery source", query: &Query{Clauses: []Clause{SubqueryClause{Clauses: []Clause{load}}}}, want: true},
		{name: "foreach source", query: &Query{Clauses: []Clause{ForeachClause{Updates: []Clause{load}}}}, want: true},
		{name: "union source", query: &Query{Clauses: []Clause{ReturnClause{}}, Union: &Query{Clauses: []Clause{load}}}, want: true},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if got := HasLoadCSV(test.query); got != test.want {
				t.Fatalf("HasLoadCSV() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestUseResolutionTransactionalDetectionAndPlanningEstimates(t *testing.T) {
	params := Params{"db": "analytics", ResolvedDatabaseParam: "analytics"}
	for _, test := range []struct {
		query string
		want  string
	}{
		{`USE analytics RETURN 1`, "analytics"},
		{`USE 'reports' RETURN 1`, "reports"},
		{`USE $db RETURN 1`, "analytics"},
		{`USE graph.byName('archive') RETURN 1`, "archive"},
		{`USE graph.byElementId('gql1:YW5hbHl0aWNz:42') RETURN 1`, "analytics"},
		{`USE analytics.current RETURN 1`, "analytics.current"},
	} {
		query, err := Parse(test.query)
		if err != nil {
			t.Fatalf("Parse(%q): %v", test.query, err)
		}
		got, selected, err := ResolveUseDatabase(query, params)
		if err != nil || !selected || got != test.want {
			t.Errorf("ResolveUseDatabase(%q) = %q, %v, %v; want %q, true, nil", test.query, got, selected, err, test.want)
		}
	}
	for _, source := range []string{
		`USE $missing RETURN 1`, `USE 1 RETURN 1`, `RETURN 1 USE analytics`,
		`USE graph.byName() RETURN 1`, `USE graph.byName(1) RETURN 1`,
		`USE graph.byElementId('bad-id') RETURN 1`,
		`USE analytics RETURN 1 UNION USE other RETURN 1`,
	} {
		query, err := Parse(source)
		if err != nil {
			continue // parser-rejected forms are already correctly invalid
		}
		if _, _, err := ResolveUseDatabase(query, params); err == nil {
			t.Errorf("ResolveUseDatabase(%q) unexpectedly succeeded", source)
		}
	}
	for _, test := range []struct {
		query string
		want  bool
	}{
		{`RETURN 1`, false},
		{`CALL { RETURN 1 } RETURN 1`, false},
		{`CALL { CREATE (:X) } IN TRANSACTIONS`, true},
		{`FOREACH (x IN [] | CALL { RETURN x } IN TRANSACTIONS)`, true},
		{`RETURN 1 UNION CALL { RETURN 2 } IN TRANSACTIONS`, true},
	} {
		query, err := Parse(test.query)
		if err != nil {
			t.Errorf("Parse(%q): %v", test.query, err)
			continue
		}
		if got := HasTransactionalSubquery(query); got != test.want {
			t.Errorf("HasTransactionalSubquery(%q) = %t, want %t", test.query, got, test.want)
		}
	}
	loadCSV, err := Parse(`LOAD CSV FROM "file:///tmp/labels.csv" AS row CREATE (:$(row.label))`)
	if err != nil {
		t.Fatal(err)
	}
	if SafeForAuthorizationPreflight(loadCSV) {
		t.Fatal("default preflight unexpectedly accepted external CSV I/O")
	}
	if !SafeForAuthorizationPreflightWithLoadCSV(loadCSV) {
		t.Fatal("authorized, cached LOAD CSV preflight was rejected")
	}
	for _, unsafe := range []string{
		`LOAD CSV FROM "file:///tmp/labels.csv" AS row CALL db.createLabel(row.label)`,
		`LOAD CSV FROM "file:///tmp/labels.csv" AS row CALL { USE other CREATE (:$(row.label)) }`,
		`LOAD CSV FROM "file:///tmp/labels.csv" AS row CALL { CREATE (:$(row.label)) } IN TRANSACTIONS`,
	} {
		query, err := Parse(unsafe)
		if err != nil {
			t.Fatal(err)
		}
		if SafeForAuthorizationPreflightWithLoadCSV(query) {
			t.Errorf("unsafe external-source preflight accepted %q", unsafe)
		}
	}

	for _, test := range []struct {
		expr Expr
		want float64
	}{
		{ListExpr{Elems: []Expr{LitExpr{Val: int64(1)}, LitExpr{Val: int64(2)}}}, 2},
		{LitExpr{Val: []any{1, 2, 3}}, 3},
		{CallExpr{Name: "range", Args: []Expr{LitExpr{Val: int64(1)}, LitExpr{Val: int64(5)}}}, 5},
		{CallExpr{Name: "range", Args: []Expr{LitExpr{Val: int64(5)}, LitExpr{Val: int64(1)}}}, 0},
		{CallExpr{Name: "range", Args: []Expr{LitExpr{Val: int64(1)}, LitExpr{Val: int64(5)}, LitExpr{Val: int64(2)}}}, 3},
		{CallExpr{Name: "other", Args: []Expr{LitExpr{Val: int64(1)}, LitExpr{Val: int64(5)}}}, 10},
	} {
		if got := estimateListLength(test.expr); got != test.want {
			t.Errorf("estimateListLength(%#v) = %v, want %v", test.expr, got, test.want)
		}
	}
}

func TestDirectExecutionRejectsUnroutedUseClause(t *testing.T) {
	query := mustParse(t, `USE analytics RETURN 1 AS value`)
	if _, err := Exec(graph.New(), query); err == nil || !strings.Contains(err.Error(), "requires database-manager routing") {
		t.Fatalf("direct USE execution error = %v, want explicit routing error", err)
	}
	result, err := ExecParams(graph.New(), query, Params{ResolvedDatabaseParam: "analytics"})
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{int64(1)}}) {
		t.Fatalf("routed USE execution = %#v, %v", result, err)
	}
}

func TestNestedUseMaySelectOnlyTheResolvedDatabaseWithoutRouter(t *testing.T) {
	for _, test := range []struct {
		name      string
		query     string
		params    Params
		want      [][]any
		wantError string
	}{
		{
			name:   "same database",
			query:  `CYPHER 25 CALL { USE gql RETURN 1 AS value } RETURN value`,
			params: Params{ResolvedDatabaseParam: "gql"},
			want:   [][]any{{int64(1)}},
		},
		{
			name:   "parameterized same database",
			query:  `CYPHER 25 CALL { USE $database RETURN 2 AS value } RETURN value`,
			params: Params{"database": "gql", ResolvedDatabaseParam: "gql"},
			want:   [][]any{{int64(2)}},
		},
		{
			name:   "scoped same database",
			query:  `CYPHER 25 UNWIND [3] AS value CALL (value) { USE gql RETURN value AS result } RETURN result`,
			params: Params{ResolvedDatabaseParam: "gql"},
			want:   [][]any{{int64(3)}},
		},
		{
			name:      "subquery evaluation failure",
			query:     `CYPHER 25 CALL { USE gql RETURN 1 / 0 AS value } RETURN value`,
			params:    Params{ResolvedDatabaseParam: "gql"},
			wantError: "division by zero",
		},
		{
			name:   "optional same database",
			query:  `CYPHER 25 OPTIONAL CALL { USE gql MATCH (n:Missing) RETURN n AS value } RETURN value`,
			params: Params{ResolvedDatabaseParam: "gql"},
			want:   [][]any{{nil}},
		},
		{
			name:   "side effect only same database",
			query:  `CYPHER 25 CALL { USE gql CREATE (:NestedUseSideEffect) } RETURN 4 AS value`,
			params: Params{ResolvedDatabaseParam: "gql"},
			want:   [][]any{{int64(4)}},
		},
		{
			name:   "transactional same database",
			query:  `CYPHER 25 UNWIND [1, 2] AS n CALL (n) { USE gql RETURN n AS value } IN TRANSACTIONS OF 1 ROW ON ERROR CONTINUE REPORT STATUS AS status RETURN value, status.committed ORDER BY value`,
			params: Params{ResolvedDatabaseParam: "gql"},
			want:   [][]any{{int64(1), true}, {int64(2), true}},
		},
		{
			name:      "transactional different database",
			query:     `CYPHER 25 UNWIND [1] AS n CALL (n) { USE other RETURN n AS value } IN TRANSACTIONS OF 1 ROW RETURN value`,
			params:    Params{ResolvedDatabaseParam: "gql"},
			wantError: `database "other" does not exist`,
		},
		{
			name:      "transactional without pinned database",
			query:     `CYPHER 25 UNWIND [1] AS n CALL (n) { USE gql RETURN n AS value } IN TRANSACTIONS OF 1 ROW RETURN value`,
			wantError: "requires database-manager routing",
		},
		{
			name:      "different database",
			query:     `CYPHER 25 CALL { USE other RETURN 1 AS value } RETURN value`,
			params:    Params{ResolvedDatabaseParam: "gql"},
			wantError: `database "other" does not exist`,
		},
		{
			name:      "invalid database parameter",
			query:     `CYPHER 25 CALL { USE $database RETURN 1 AS value } RETURN value`,
			params:    Params{ResolvedDatabaseParam: "gql"},
			wantError: "USE parameter $database",
		},
		{
			name:      "no pinned database",
			query:     `CYPHER 25 CALL { USE gql RETURN 1 AS value } RETURN value`,
			wantError: "requires database-manager routing",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			query := mustParse(t, test.query)
			result, err := ExecParams(graph.New(), query, test.params)
			if test.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantError) {
					t.Fatalf("nested USE error = %v, want substring %q", err, test.wantError)
				}
				return
			}
			if err != nil || result == nil || !reflect.DeepEqual(result.Rows, test.want) {
				t.Fatalf("nested USE rows = %#v, err=%v; want %#v", result, err, test.want)
			}
		})
	}
}

func TestExecParamsFromRowsSortsAndProjectsInputColumns(t *testing.T) {
	result, err := ExecParamsFromRows(graph.New(), mustParse(t, `WITH left + right AS total RETURN total`), nil, []map[string]any{{"right": int64(2), "left": int64(3)}})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result.Columns, []string{"total"}) || !reflect.DeepEqual(result.Rows, [][]any{{int64(5)}}) {
		t.Fatalf("ExecParamsFromRows result = %#v", result)
	}
	if _, err := ExecParamsFromRows(graph.New(), mustParse(t, `RETURN missing`), nil, []map[string]any{{"known": 1}}); err == nil {
		t.Fatal("ExecParamsFromRows accepted an unbound variable")
	}
}

func TestExecParamsFromRowsPreservesDeclaredColumnsWhenEmpty(t *testing.T) {
	result, err := ExecParamsFromRowsWithInitialVariables(graph.New(), mustParse(t, `RETURN name`), nil, nil, []string{"name"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result.Columns, []string{"name"}) || len(result.Rows) != 0 {
		t.Fatalf("empty input result = %#v; want empty result with declared column", result)
	}
}

func TestSanitizeVisibleValuesAcrossNestedGraphValues(t *testing.T) {
	node := &graph.Node{ID: 1, Labels: []string{"Person"}, Props: graph.Properties{"name": "Ada", "secret": "hidden"}}
	relationship := &graph.Relationship{ID: 2, Type: "KNOWS", Props: graph.Properties{"since": int64(2020), "secret": "hidden"}}
	ctx := NewEvalCtx(graph.New(), Params{EntityPropertyAccessFilterParam: EntityPropertyAccessFilter(func(kind string, entity any, key string, _ *graph.Graph) (bool, error) {
		if key == "fail" {
			return false, fmt.Errorf("filter failure")
		}
		return key != "secret", nil
	})})
	for _, input := range []any{node, relationship, PathValue{node, relationship}, []any{node, []any{relationship}}, map[string]any{"nested": node}} {
		if _, err := sanitizeVisibleValue(ctx, input); err != nil {
			t.Errorf("sanitizeVisibleValue(%T): %v", input, err)
		}
	}
	visible, err := sanitizeVisibleValue(ctx, node)
	if err != nil {
		t.Fatal(err)
	}
	cleanNode := visible.(*graph.Node)
	if cleanNode == node || cleanNode.Props["name"] != "Ada" || cleanNode.Props["secret"] != nil || len(cleanNode.Labels) != 1 {
		t.Fatalf("sanitized node = %#v", cleanNode)
	}
	if _, err := sanitizeVisibleValue(ctx, &graph.Node{Props: graph.Properties{"fail": true}}); err == nil {
		t.Fatal("property filter error was ignored")
	}
	plain, err := sanitizeVisibleValue(nil, node)
	if err != nil || plain != node {
		t.Fatalf("nil-context sanitization = %#v, %v", plain, err)
	}
}

func TestAuthorizationConstantExpressionShapes(t *testing.T) {
	params := Params{"value": int64(4)}
	constant := []Expr{
		LitExpr{Val: int64(1)}, ParamExpr{Name: "value"},
		ListExpr{Elems: []Expr{LitExpr{Val: true}, ParamExpr{Name: "value"}}},
		MapExpr{Keys: []string{"x"}, Vals: []Expr{ParamExpr{Name: "value"}}},
		BinExpr{L: ParamExpr{Name: "value"}, Op: "+", R: LitExpr{Val: int64(2)}},
		UnExpr{Op: "-", X: LitExpr{Val: int64(3)}},
		IndexExpr{Target: ListExpr{Elems: []Expr{LitExpr{Val: "ok"}}}, Index: LitExpr{Val: int64(0)}},
		SliceExpr{Target: ListExpr{Elems: []Expr{LitExpr{Val: 1}}}, To: LitExpr{Val: int64(1)}},
		CaseExpr{Whens: []CaseWhen{{When: LitExpr{Val: true}, Then: LitExpr{Val: "yes"}}}, Else: LitExpr{Val: "no"}},
		CallExpr{Name: "toupper", Args: []Expr{LitExpr{Val: "safe"}}},
	}
	for _, expression := range constant {
		if _, ok, err := EvaluateConstantExpression(expression, params); !ok || err != nil {
			t.Errorf("EvaluateConstantExpression(%T) = constant %t, err %v", expression, ok, err)
		}
	}
	for _, expression := range []Expr{
		VarExpr{Name: "row"},
		CallExpr{Name: "randomUUID"},
		ListExpr{Elems: []Expr{VarExpr{Name: "row"}}},
		MapProjectionExpr{Source: VarExpr{Name: "row"}},
		LabeledExpr{Value: VarExpr{Name: "y"}},
	} {
		if _, ok, err := EvaluateConstantExpression(expression, params); ok || err != nil {
			t.Errorf("EvaluateConstantExpression(%T) = constant %t, err %v; want nonconstant", expression, ok, err)
		}
	}
	if _, ok, err := EvaluateConstantExpression(BinExpr{L: LitExpr{Val: int64(1)}, Op: "/", R: LitExpr{Val: int64(0)}}, params); !ok || err == nil {
		t.Errorf("constant evaluation error = constant %t, err %v", ok, err)
	}
}

func TestExplicitGroupingExpressionCoverageShapes(t *testing.T) {
	keys := map[string]bool{"x": true, "(x + 1)": true}
	for _, expression := range []Expr{
		LitExpr{Val: int64(1)},
		VarExpr{Name: "x"},
		BinExpr{L: VarExpr{Name: "x"}, Op: "+", R: LitExpr{Val: int64(1)}},
		UnExpr{Op: "-", X: VarExpr{Name: "x"}},
		CallExpr{Name: "abs", Args: []Expr{VarExpr{Name: "x"}}},
		ListExpr{Elems: []Expr{VarExpr{Name: "x"}}},
		MapExpr{Keys: []string{"x"}, Vals: []Expr{VarExpr{Name: "x"}}},
		CaseExpr{Operand: VarExpr{Name: "x"}, Whens: []CaseWhen{{When: LitExpr{Val: int64(1)}, Then: VarExpr{Name: "x"}}}, Else: VarExpr{Name: "x"}},
	} {
		if !explicitGroupingExpressionCovered(expression, keys) {
			t.Errorf("explicitGroupingExpressionCovered(%s) = false", exprText(expression))
		}
	}
	for _, expression := range []Expr{
		VarExpr{Name: "y"},
		CallExpr{Name: "count", Args: []Expr{VarExpr{Name: "x"}}},
		MapProjectionExpr{Source: VarExpr{Name: "y"}},
	} {
		if explicitGroupingExpressionCovered(expression, keys) {
			t.Errorf("explicitGroupingExpressionCovered(%s) = true", exprText(expression))
		}
	}
}

func TestTemporalStringAndVectorCoordinateAdapters(t *testing.T) {
	values := []interface{ TemporalString() string }{
		DateValue{}, DateTimeValue{}, LocalDateTimeValue{}, TimeValue{}, LocalTimeValue{}, DurationValue{}, PointValue{},
	}
	for _, value := range values {
		if got, want := value.TemporalString(), value.(fmt.Stringer).String(); got != want {
			t.Errorf("%T TemporalString() = %q, String() = %q", value, got, want)
		}
	}
	for _, value := range []any{graph.Float32List{1, 2}, graph.NewVector("FLOAT64", []any{float64(1), float64(2)})} {
		if values, ok := vectorCoordinates(value); !ok || len(values) != 2 {
			t.Errorf("vectorCoordinates(%T) = %#v, %t", value, values, ok)
		}
	}
	if values, ok := vectorCoordinates(1); ok || values != nil {
		t.Errorf("vectorCoordinates(scalar) = %#v, %t", values, ok)
	}
}

func TestInstantFormatFieldVariants(t *testing.T) {
	value := time.Date(2020, time.May, 4, 0, 5, 6, 123000000, time.FixedZone("Test/Offset", 90*60))
	cases := []struct {
		field byte
		width int
		date  bool
		time  bool
		zone  bool
		want  string
	}{
		{'y', 2, true, false, false, "20"}, {'u', 1, true, false, false, "2020"},
		{'G', 1, true, false, false, "AD"}, {'G', 4, true, false, false, "Anno Domini"},
		{'G', 5, true, false, false, "A"},
		{'M', 1, true, false, false, "5"}, {'M', 2, true, false, false, "05"},
		{'M', 3, true, false, false, "May"}, {'L', 4, true, false, false, "May"},
		{'L', 5, true, false, false, "M"}, {'d', 2, true, false, false, "04"},
		{'D', 3, true, false, false, "125"}, {'g', 1, true, false, false, "58973"},
		{'Y', 2, true, false, false, "20"}, {'Y', 4, true, false, false, "2020"}, {'W', 1, true, false, false, "2"},
		{'F', 1, true, false, false, "1"}, {'E', 1, true, false, false, "Mon"},
		{'E', 4, true, false, false, "Monday"}, {'E', 5, true, false, false, "M"},
		{'e', 1, true, false, false, "2"}, {'e', 2, true, false, false, "02"},
		{'c', 3, true, false, false, "Mon"}, {'c', 4, true, false, false, "Monday"}, {'c', 5, true, false, false, "M"},
		{'Q', 3, true, false, false, "Q2"}, {'q', 4, true, false, false, "2nd quarter"}, {'Q', 5, true, false, false, "2"},
		{'Q', 1, true, false, false, "2"}, {'Q', 2, true, false, false, "02"}, {'q', 2, true, false, false, "02"},
		{'w', 2, true, false, false, "19"}, {'H', 2, false, true, false, "00"},
		{'k', 1, false, true, false, "24"}, {'h', 1, false, true, false, "12"},
		{'K', 1, false, true, false, "0"}, {'m', 1, false, true, false, "5"},
		{'s', 2, false, true, false, "06"}, {'S', 3, false, true, false, "123"},
		{'S', 9, false, true, false, "123000000"}, {'n', 1, false, true, false, "123000000"},
		{'A', 1, false, true, false, "306123"}, {'N', 1, false, true, false, "306123000000"},
		{'a', 1, false, true, false, "AM"}, {'B', 1, false, true, false, "in the morning"},
		{'X', 1, false, false, true, "+0130"}, {'X', 2, false, false, true, "+0130"},
		{'X', 3, false, false, true, "+01:30"},
		{'x', 3, false, false, true, "+01:30"}, {'Z', 4, false, false, true, "GMT+01:30"},
		{'Z', 5, false, false, true, "+01:30"}, {'O', 1, false, false, true, "GMT+1:30"},
		{'O', 4, false, false, true, "GMT+01:30"}, {'z', 1, false, false, true, "Test/Offset"},
		{'v', 1, false, false, true, "Test/Offset"}, {'V', 2, false, false, true, "Test/Offset"},
	}
	for _, test := range cases {
		got, err := formatInstantField(value, test.field, test.width, test.date, test.time, test.zone)
		if err != nil || got != test.want {
			t.Errorf("formatInstantField(%q, %d) = %q, %v; want %q", test.field, test.width, got, err, test.want)
		}
	}
	for _, test := range []struct {
		field byte
		width int
		date  bool
		time  bool
		zone  bool
	}{
		{'y', 1, false, true, false}, {'H', 1, true, false, false},
		{'X', 1, false, true, false}, {'S', 10, false, true, false}, {'Q', 6, true, false, false}, {'?', 1, true, true, true},
	} {
		if _, err := formatInstantField(value, test.field, test.width, test.date, test.time, test.zone); err == nil {
			t.Errorf("formatInstantField(%q, %d) unexpectedly succeeded", test.field, test.width)
		}
	}
}

func TestInstantFormatDayOfYearWidth(t *testing.T) {
	value := time.Date(2024, time.January, 4, 0, 0, 0, 0, time.UTC)
	for width, want := range map[int]string{1: "4", 2: "04", 3: "004"} {
		got, err := formatInstantDayOfYear(value, width)
		if err != nil || got != want {
			t.Errorf("formatInstantDayOfYear(%d) = %q, %v; want %q", width, got, err, want)
		}
	}
	for _, width := range []int{0, 4} {
		if _, err := formatInstantDayOfYear(value, width); err == nil {
			t.Errorf("formatInstantDayOfYear accepted invalid width %d", width)
		}
	}
}

func TestInstantFormatYearSignAndPadding(t *testing.T) {
	tests := []struct {
		name  string
		value time.Time
		field byte
		width int
		want  string
	}{
		{name: "negative proleptic year padded to four digits", value: time.Date(-1, 1, 4, 0, 0, 0, 0, time.UTC), field: 'u', width: 4, want: "-0001"},
		{name: "negative proleptic year width three", value: time.Date(-1, 1, 4, 0, 0, 0, 0, time.UTC), field: 'u', width: 3, want: "-001"},
		{name: "negative proleptic year width one", value: time.Date(-1, 1, 4, 0, 0, 0, 0, time.UTC), field: 'u', width: 1, want: "-1"},
		{name: "negative proleptic year reduced form", value: time.Date(-1, 1, 4, 0, 0, 0, 0, time.UTC), field: 'u', width: 2, want: "01"},
		{name: "extended proleptic year sign at width four", value: time.Date(10000, 1, 4, 0, 0, 0, 0, time.UTC), field: 'u', width: 4, want: "+10000"},
		{name: "extended proleptic year no sign below width four", value: time.Date(10000, 1, 4, 0, 0, 0, 0, time.UTC), field: 'u', width: 3, want: "10000"},
		{name: "reduced proleptic year", value: time.Date(2024, 1, 4, 0, 0, 0, 0, time.UTC), field: 'u', width: 2, want: "24"},
		{name: "year of era for year zero", value: time.Date(0, 1, 4, 0, 0, 0, 0, time.UTC), field: 'y', width: 4, want: "0001"},
		{name: "year of era for negative proleptic year", value: time.Date(-1, 1, 4, 0, 0, 0, 0, time.UTC), field: 'y', width: 1, want: "2"},
		{name: "extended year of era sign at width four", value: time.Date(10000, 1, 4, 0, 0, 0, 0, time.UTC), field: 'y', width: 4, want: "+10000"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := formatInstantField(test.value, test.field, test.width, true, false, false)
			if err != nil || got != test.want {
				t.Fatalf("formatInstantField(%c, %d) = %q, %v; want %q", test.field, test.width, got, err, test.want)
			}
		})
	}
	for _, test := range []struct {
		year  int
		field byte
		width int
	}{
		{year: 2024, field: 'x', width: 4},
		{year: 2024, field: 'u', width: 0},
		{year: 2024, field: 'u', width: 20},
	} {
		if _, err := formatInstantYear(test.year, test.field, test.width); err == nil {
			t.Errorf("formatInstantYear(%d, %q, %d) unexpectedly succeeded", test.year, test.field, test.width)
		}
	}
}

func TestFormatFlexibleDayPeriodWidthsAndBoundaries(t *testing.T) {
	if _, err := formatFlexibleDayPeriodWithFactory(time.Time{}, 2, func(int, string) (*datetimeformat.DateTimeFormat, error) {
		t.Fatal("formatter factory called for unsupported width")
		return nil, nil
	}); err == nil {
		t.Fatal("unsupported day-period width unexpectedly succeeded")
	}
	for _, test := range []struct {
		name  string
		hour  int
		width int
		want  string
	}{
		{"short morning", 9, 1, "in the morning"},
		{"full morning", 9, 4, "in the morning"},
		{"short afternoon", 13, 1, "in the afternoon"},
		{"full evening", 19, 4, "in the evening"},
		{"short night", 22, 1, "at night"},
		{"midnight", 0, 1, "midnight"},
		{"noon", 12, 4, "noon"},
	} {
		t.Run(test.name, func(t *testing.T) {
			value := time.Date(2026, time.May, 8, test.hour, 0, 0, 0, time.UTC)
			got, err := formatInstantField(value, 'B', test.width, false, true, false)
			if err != nil || got != test.want {
				t.Fatalf("B%d at %02d:00 = %q, %v; want %q", test.width, test.hour, got, err, test.want)
			}
		})
	}
	for _, width := range []int{0, 2, 3, 6} {
		if _, err := formatInstantField(time.Time{}, 'B', width, false, true, false); err == nil {
			t.Errorf("B%d was accepted; want unsupported-width error", width)
		}
	}
	if _, err := newFlexibleDayPeriodFormatter(1, "Not/A_Timezone"); err == nil {
		t.Fatal("invalid formatter timezone unexpectedly succeeded")
	}
	noPeriod, err := datetimeformat.New(locale.List{locale.MustParse("en-US")}, datetimeformat.Options{
		TimeZone: "UTC", Year: datetimeformat.NumericFieldStyle,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := flexibleDayPeriodPart(noPeriod, time.Now()); err == nil {
		t.Fatal("formatter without a day-period part unexpectedly succeeded")
	}
	localWallClock := time.Date(2026, time.May, 8, 9, 0, 0, 0, time.FixedZone("test+14", 14*60*60))
	if got, err := formatFlexibleDayPeriod(localWallClock, 1); err != nil || got != "in the morning" {
		t.Fatalf("B at local 09:00 with +14:00 zone = %q, %v; want local morning", got, err)
	}
}

func TestFormatFlexibleDayPeriodConcurrentFirstUse(t *testing.T) {
	for width := 1; width <= 5; width++ {
		temporalDayPeriodFormatters.Delete(width)
	}
	tests := []struct {
		hour  int
		width int
		want  string
	}{
		{0, 1, "midnight"},
		{9, 1, "in the morning"},
		{13, 4, "in the afternoon"},
		{19, 4, "in the evening"},
		{0, 5, "mi"},
	}
	start := make(chan struct{})
	var workers sync.WaitGroup
	for i := 0; i < 25; i++ {
		test := tests[i%len(tests)]
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			value := time.Date(2026, time.May, 8, test.hour, 0, 0, 0, time.UTC)
			for attempt := 0; attempt < 25; attempt++ {
				got, err := formatFlexibleDayPeriod(value, test.width)
				if err != nil || got != test.want {
					t.Errorf("concurrent B%d at %02d:00 = %q, %v; want %q", test.width, test.hour, got, err, test.want)
					return
				}
			}
		}()
	}
	close(start)
	workers.Wait()
}

func TestFormatZoneFieldWidths(t *testing.T) {
	for _, test := range []struct {
		field byte
		width int
	}{
		{'V', 2}, {'O', 1}, {'O', 4}, {'v', 1}, {'v', 4},
		{'z', 1}, {'z', 4}, {'X', 1}, {'x', 5}, {'Z', 4},
	} {
		if err := validateFormatZoneFieldWidth(test.field, test.width); err != nil {
			t.Errorf("validateFormatZoneFieldWidth(%q, %d): %v", test.field, test.width, err)
		}
	}
	for _, test := range []struct {
		field byte
		width int
	}{
		{'V', 1}, {'V', 3}, {'O', 2}, {'O', 3}, {'v', 2}, {'v', 3},
		{'z', 0}, {'z', 5}, {'z', 6}, {'X', 0}, {'X', 6}, {'x', 6}, {'Z', 6},
	} {
		if err := validateFormatZoneFieldWidth(test.field, test.width); err == nil {
			t.Errorf("validateFormatZoneFieldWidth(%q, %d) unexpectedly succeeded", test.field, test.width)
		}
	}
	if err := validateFormatZoneFieldWidth('y', 1); err == nil {
		t.Fatal("non-zone field unexpectedly passed zone width validation")
	}
}

func TestFormatTemporalZoneID(t *testing.T) {
	for _, test := range []struct {
		value time.Time
		want  string
	}{
		{value: time.Date(2024, 1, 2, 12, 0, 0, 0, time.UTC), want: "Z"},
		{value: time.Date(2024, 1, 2, 12, 0, 0, 0, time.FixedZone("UTC", 0)), want: "UTC"},
		{value: time.Date(2024, 1, 2, 12, 0, 0, 0, time.FixedZone("", 5*3600+30*60)), want: "+05:30"},
		{value: time.Date(2024, 1, 2, 12, 0, 0, 0, time.FixedZone("+0530", 5*3600+30*60)), want: "+05:30"},
		{value: time.Date(2024, 1, 2, 12, 0, 0, 0, time.FixedZone("Europe/Rome", 3600)), want: "Europe/Rome"},
		{value: time.Date(2024, 1, 2, 12, 0, 0, 0, time.FixedZone("Etc/GMT+5", -5*3600)), want: "Etc/GMT+5"},
	} {
		if got := formatTemporalZoneID(test.value); got != test.want {
			t.Errorf("formatTemporalZoneID(%s) = %q, want %q", test.value, got, test.want)
		}
	}
}

func TestInstantFormatZoneOffsetVariants(t *testing.T) {
	fields := []struct {
		value time.Time
		field byte
		width int
		want  string
	}{
		{time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), 'X', 1, "Z"},
		{time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), 'x', 1, "+00"},
		{time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), 'x', 2, "+0000"},
		{time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), 'x', 3, "+00:00"},
		{time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), 'Z', 1, "+0000"},
		{time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), 'Z', 4, "GMT"},
		{time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), 'Z', 5, "Z"},
		{time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), 'O', 1, "GMT"},
		{time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), 'O', 4, "GMT"},
		{time.Date(2020, 1, 1, 0, 0, 0, 0, time.FixedZone("offset", 3600)), 'O', 1, "GMT+1"},
		{time.Date(2020, 1, 1, 0, 0, 0, 0, time.FixedZone("offset", -5*3600-30*60)), 'O', 1, "GMT-5:30"},
		{time.Date(2020, 1, 1, 0, 0, 0, 0, time.FixedZone("offset", 3600)), 'X', 1, "+01"},
		{time.Date(2020, 1, 1, 0, 0, 0, 0, time.FixedZone("offset", -5*3600-30*60)), 'X', 3, "-05:30"},
		{time.Date(2020, 1, 1, 0, 0, 0, 0, time.FixedZone("offset", 3600+2*60+3)), 'X', 5, "+01:02:03"},
		{time.Date(2020, 1, 1, 0, 0, 0, 0, time.FixedZone("offset", 3600+2*60+3)), 'X', 1, "+0102"},
		{time.Date(2020, 1, 1, 0, 0, 0, 0, time.FixedZone("offset", 3600+30*60)), 'Z', 2, "+0130"},
		{time.Date(2020, 1, 1, 0, 0, 0, 0, time.FixedZone("offset", 3600+30*60)), 'X', 4, "+0130"},
		{time.Date(2020, 1, 1, 0, 0, 0, 0, time.FixedZone("offset", 3600+30*60)), 'X', 1, "+0130"},
		{time.Date(2020, 1, 1, 0, 0, 0, 0, time.FixedZone("offset", 3600+30*60)), 'x', 1, "+0130"},
	}
	for _, test := range fields {
		got, err := formatInstantField(test.value, test.field, test.width, false, true, true)
		if err != nil || got != test.want {
			t.Errorf("formatInstantField(%q, %d, %s) = %q, %v; want %q", test.field, test.width, test.value.Location(), got, err, test.want)
		}
	}
	for _, test := range []struct {
		value time.Time
		want  string
	}{
		{time.Date(2020, 1, 1, 9, 0, 0, 0, time.UTC), "in the morning"},
		{time.Date(2020, 1, 1, 13, 0, 0, 0, time.UTC), "in the afternoon"},
		{time.Date(2020, 1, 1, 19, 0, 0, 0, time.UTC), "in the evening"},
		{time.Date(2020, 1, 1, 22, 0, 0, 0, time.UTC), "at night"},
	} {
		got, err := formatInstantField(test.value, 'B', 1, false, true, false)
		if err != nil || got != test.want {
			t.Errorf("day period = %q, %v; want %q", got, err, test.want)
		}
	}
	pm, err := formatInstantField(time.Date(2020, 1, 1, 13, 0, 0, 0, time.UTC), 'a', 1, false, true, false)
	if err != nil || pm != "PM" {
		t.Errorf("PM marker = %q, %v", pm, err)
	}
}

func TestInstantFormatFieldRejectsMissingDateOrTimeComponents(t *testing.T) {
	value := time.Date(2020, time.January, 2, 3, 4, 5, 6, time.UTC)
	for _, field := range []byte("yuGMLdDgYWF EecQq w") {
		if field == ' ' {
			continue
		}
		if _, err := formatInstantField(value, field, 1, false, true, false); err == nil {
			t.Errorf("date field %q accepted a time-only value", field)
		}
	}
	for _, field := range []byte("HkhKmsSnANaB") {
		if _, err := formatInstantField(value, field, 1, true, false, false); err == nil {
			t.Errorf("time field %q accepted a date-only value", field)
		}
	}
}

func TestFormatInstantDispatchAndPatternErrors(t *testing.T) {
	for _, test := range []struct {
		value any
		date  bool
		time  bool
		zone  bool
		valid bool
	}{
		{DateValue{}, true, false, false, true},
		{LocalTimeValue{}, false, true, false, true},
		{TimeValue{}, false, true, true, true},
		{LocalDateTimeValue{}, true, true, false, true},
		{DateTimeValue{}, true, true, true, true},
		{DurationValue{}, false, false, false, false},
	} {
		_, date, clock, zone, valid := formatInstant(test.value)
		if date != test.date || clock != test.time || zone != test.zone || valid != test.valid {
			t.Errorf("formatInstant(%T) flags = %t %t %t %t", test.value, date, clock, zone, valid)
		}
	}
	if _, err := formatInstantPattern(time.Time{}, "'unfinished", true, true, false); err == nil {
		t.Fatal("formatInstantPattern accepted unterminated quoted literal")
	}
	if _, err := formatInstantPattern(time.Time{}, "qqq", true, true, false); err != nil {
		t.Fatalf("quarter format pattern: %v", err)
	}
	if _, err := formatInstantPattern(time.Time{}, "yyyy", false, true, false); err == nil {
		t.Fatal("formatInstantPattern used a date field on a time-only value")
	}
}

func TestCypherFormatPatternLiteralAndFailureBranches(t *testing.T) {
	value := time.Date(2024, time.January, 2, 3, 4, 5, 600700800, time.UTC)
	if got, err := formatInstantPattern(value, `yyyy-MM-dd'T'HH:mm:ss.SSSXXX''`, true, true, true); err != nil || got != `2024-01-02T03:04:05.600Z'` {
		t.Fatalf("quoted/escaped pattern = %q, %v", got, err)
	}
	if got, err := formatInstantPattern(value, `'a''b'`, true, true, true); err != nil || got != "a'b" {
		t.Fatalf("escaped quote in quoted literal = %q, %v", got, err)
	}
	if got, err := formatInstantPattern(value, `"year" yyyy "month" MM`, true, true, true); err != nil || got != "year 2024 month 01" {
		t.Fatalf("double-quoted format text = %q, %v", got, err)
	}
	if got, err := formatInstantPattern(value, `"day ""quoted"""`, true, true, true); err != nil || got != `day "quoted"` {
		t.Fatalf("escaped quote in double-quoted format text = %q, %v", got, err)
	}
	for _, pattern := range []string{"'unfinished", `"unfinished`, "ppp", "p-", "pJ", "j"} {
		if _, err := formatInstantPattern(value, pattern, true, true, true); err == nil {
			t.Errorf("formatInstantPattern(%q) unexpectedly succeeded", pattern)
		}
	}
	if _, err := formatInstantPattern(value, "yyyy", false, true, false); err == nil {
		t.Fatal("date-only field unexpectedly formatted from a time-only value")
	}
}

func TestCypherDurationFormatPatternBranches(t *testing.T) {
	duration := DurationValue{Months: 16, Days: 25, Seconds: 18_367, Nanos: 8_009_010}
	got, err := formatDurationPattern(duration, `y/q/M '|' w/d '|' h/m/s '|' A/n/N`)
	if err != nil || got != "1/1/1 | 3/4 | 5/6/7 | 8/0/9010" {
		t.Fatalf("duration pattern = %q, %v", got, err)
	}
	for _, test := range []struct {
		pattern string
		want    string
	}{
		{"A", "18367008"},
		{"N", "18367008009010"},
		{"SSS", "008"},
		{"SSSSSSSSS", "008009010"},
		{"h/s", "5/367"},
		{"h/A", "5/367008"},
		{"h/m/A", "5/6/7008"},
		{"h/m/s/A/N", "5/6/7/8/9010"},
		{"q", "5"},
		{"y/M", "1/4"},
		{"pppM", " 16"},
		{"pppy", "  1"},
		{"y['-'[M]]", "1[-[4]]"},
		{"y['['M']']", "1[[4]]"},
		{"y'['M']'", "1[4]"},
		{"d", "25"},
		{"h/N", "5/367008009010"},
		{"h/s/N", "5/367/8009010"},
	} {
		if got, err := formatDurationPattern(duration, test.pattern); err != nil || got != test.want {
			t.Errorf("duration pattern %q = %q, %v; want %q", test.pattern, got, err, test.want)
		}
	}
	if got, err := formatDurationPattern(duration, `''yy`); err != nil || got != "'01" {
		t.Errorf("escaped quote and repeated field = %q, %v", got, err)
	}
	if got, err := formatDurationPattern(duration, `'a''b'`); err != nil || got != "a'b" {
		t.Errorf("quoted duration literal with escaped quote = %q, %v", got, err)
	}
	if got, err := formatDurationPattern(DurationValue{Months: 16}, `"years" M`); err != nil || got != "years 16" {
		t.Errorf("double-quoted duration literal affected month conversion: %q, %v", got, err)
	}
	if got, err := formatDurationPattern(duration, `"day ""quoted"""`); err != nil || got != `day "quoted"` {
		t.Errorf("escaped quote in double-quoted duration literal = %q, %v", got, err)
	}
	if got, err := formatDurationPattern(duration, "M"); err != nil || got != "16" {
		t.Errorf("unaggregated months = %q, %v", got, err)
	}
	if got, err := formatDurationPattern(DurationValue{Seconds: 67}, "s"); err != nil || got != "67" {
		t.Errorf("unaggregated seconds = %q, %v", got, err)
	}
	for _, test := range []struct {
		value   DurationValue
		pattern string
		want    string
	}{
		{value: DurationValue{Seconds: -1}, pattern: "s", want: "-1"},
		{value: DurationValue{Seconds: -1}, pattern: "ss", want: "-1"},
		{value: DurationValue{Nanos: -8}, pattern: "NNN", want: "0-8"},
	} {
		if got, err := formatDurationPattern(test.value, test.pattern); err != nil || got != test.want {
			t.Errorf("negative duration pattern %#v/%q = %q, %v; want %q", test.value, test.pattern, got, err, test.want)
		}
	}
	for _, pattern := range []string{"'unfinished", `"unfinished`, "p", "pp", "pMM", "x", "E", "#", "{y}"} {
		if _, err := formatDurationPattern(duration, pattern); err == nil {
			t.Errorf("formatDurationPattern(%q) unexpectedly succeeded", pattern)
		}
	}
	if got, err := formatDurationPattern(DurationValue{Months: 16, Days: 25, Seconds: 120}, "u Q L W D m"); err != nil || got != "1 1 1 3 4 2" {
		t.Errorf("duration aliases = %q, %v", got, err)
	}
}

func TestCypherDurationFormatPatternAvoidsOverflowForLargeSubsecondUnits(t *testing.T) {
	value := DurationValue{Seconds: 10_000_000_000}
	for _, test := range []struct {
		pattern string
		want    string
	}{
		{"A", "10000000000000"},
		{"N", "10000000000000000000"},
		{"h/N", "2777777/2800000000000"},
		{"h/m/N", "2777777/46/40000000000"},
	} {
		got, err := formatDurationPattern(value, test.pattern)
		if err != nil || got != test.want {
			t.Errorf("formatDurationPattern(%#v, %q) = %q, %v; want %q", value, test.pattern, got, err, test.want)
		}
	}
	negative := DurationValue{Seconds: -10_000_000_000}
	if got, err := formatDurationPattern(negative, "N"); err != nil || got != "-10000000000000000000" {
		t.Errorf("formatDurationPattern(negative, N) = %q, %v; want -10000000000000000000", got, err)
	}
	if got, err := formatDurationPattern(DurationValue{Nanos: -8}, "NNN"); err != nil || got != "0-8" {
		t.Errorf("formatDurationPattern(small negative, NNN) = %q, %v; want 0-8", got, err)
	}
}

func TestDurationFormatIntegerPaddingAndCheckedAdditionBranches(t *testing.T) {
	for _, test := range []struct {
		value int64
		width int
		want  string
	}{
		{8, 3, "008"},
		{-8, 3, "0-8"},
		{123, 2, "123"},
	} {
		var output strings.Builder
		writeFormatBigInteger(&output, big.NewInt(test.value), test.width)
		if output.String() != test.want {
			t.Errorf("writeFormatBigInteger(%d, %d) = %q; want %q", test.value, test.width, output.String(), test.want)
		}
	}
	for _, test := range []struct {
		start, add int64
		want, ok   int64
		valid      bool
	}{
		{1, 2, 3, 0, true},
		{math.MaxInt64, 1, 0, 0, false},
		{math.MinInt64, -1, 0, 0, false},
	} {
		value := test.start
		ok := addDurationInt64(&value, test.add)
		if ok != test.valid || ok && value != test.want {
			t.Errorf("addDurationInt64(%d, %d) = (%d, %v); want (%d, %v)", test.start, test.add, value, ok, test.want, test.valid)
		}
	}
}

func TestCypherFormatDirectArgumentValidation(t *testing.T) {
	date := DateValue{t: time.Date(2020, 1, 2, 0, 0, 0, 0, time.UTC)}
	if _, err := fnCypherFormat([]any{date}); err != nil {
		t.Errorf("single-argument temporal format: %v", err)
	}
	if _, err := fnCypherFormat([]any{DurationValue{Seconds: 1}, "x"}); err == nil {
		t.Error("unsupported duration format pattern unexpectedly succeeded")
	}
	for _, args := range [][]any{nil, {date, "x", "extra"}, {date, 1}, {"not temporal"}} {
		if _, err := fnCypherFormat(args); err == nil {
			t.Errorf("fnCypherFormat(%#v) unexpectedly succeeded", args)
		}
	}
	for _, args := range [][]any{{nil}, {date, nil}} {
		if got, err := fnCypherFormat(args); err != nil || got != nil {
			t.Errorf("fnCypherFormat(%#v) = %#v, %v; want null", args, got, err)
		}
	}
	if got, err := formatInstantField(time.Date(0, 1, 1, 0, 0, 0, 0, time.UTC), 'G', 1, true, false, false); err != nil || got != "BC" {
		t.Errorf("BC era = %q, %v", got, err)
	}
}

func TestFormatPatternHasAnyIgnoresQuotedFields(t *testing.T) {
	for _, test := range []struct {
		pattern string
		fields  string
		want    bool
	}{
		{"'y' M", "y", false},
		{"'y' M", "M", true},
		{"''y", "y", true},
		{"'y''M'", "yM", false},
		{`"y" M`, "y", false},
		{`"y" M`, "M", true},
		{`"a ""y""" M`, "y", false},
		{`""y`, "y", true},
	} {
		if got := formatPatternHasAny(test.pattern, test.fields); got != test.want {
			t.Errorf("formatPatternHasAny(%q, %q) = %t, want %t", test.pattern, test.fields, got, test.want)
		}
	}
}

func TestVectorConversionBoundaryHelpers(t *testing.T) {
	for _, test := range []struct {
		value any
		typ   string
		want  int64
		ok    bool
	}{
		{int64(127), "INTEGER8", 127, true},
		{int64(-128), "INTEGER8", -128, true},
		{int64(128), "INTEGER8", 0, false},
		{float64(4), "INTEGER16", 4, true},
		{float64(4.5), "INTEGER16", 0, false},
		{float64(math.NaN()), "INTEGER16", 0, false},
		{int64(1), "UNKNOWN", 0, false},
	} {
		got, ok := vectorInteger(test.value, test.typ)
		if got != test.want || ok != test.ok {
			t.Errorf("vectorInteger(%#v, %q) = %d, %t", test.value, test.typ, got, ok)
		}
	}
	for _, value := range []any{int(3), int64(4), float32(5), float64(6)} {
		if _, ok := vectorNumber(value); !ok {
			t.Errorf("vectorNumber(%T) rejected numeric value", value)
		}
	}
	if _, ok := vectorNumber("1"); ok {
		t.Error("vectorNumber accepted a string")
	}
	for value, want := range map[any]int{int(2): 2, int64(3): 3} {
		if got, ok := vectorDimension(value); !ok || got != want {
			t.Errorf("vectorDimension(%T) = %d, %t", value, got, ok)
		}
	}
	if _, ok := vectorDimension("2"); ok {
		t.Error("vectorDimension accepted a string")
	}
	for _, input := range []any{"[1, 2.5]", []any{int64(1), float64(2)}, graph.Float32List{1, 2}} {
		values, err := vectorInputValues(input)
		if err != nil || len(values) != 2 {
			t.Errorf("vectorInputValues(%T) = %#v, %v", input, values, err)
		}
	}
	for _, input := range []any{"x", "[]", "[1, nope]", []any{"bad"}, 1} {
		if _, err := vectorInputValues(input); err == nil {
			t.Errorf("vectorInputValues(%#v) unexpectedly succeeded", input)
		}
	}
	for _, test := range []struct {
		value any
		typ   string
		want  bool
	}{
		{graph.NewVector("INTEGER64", []any{int64(1), int64(2)}), "VECTOR<INTEGER64>(2)", true},
		{graph.NewVector("FLOAT64", []any{float64(1), float64(2)}), "VECTOR<FLOAT64>(2)", true},
		{graph.NewVector("INTEGER64", []any{int64(1), int64(2)}), "VECTOR", true},
		{graph.NewVector("INTEGER64", []any{int64(1), int64(2)}), "VECTOR<INTEGER64>", true},
		{graph.NewVector("INTEGER64", []any{int64(1), int64(2)}), "VECTOR(2)", true},
		{graph.NewVector("INTEGER64", []any{int64(1), int64(2)}), "VECTOR(2, INTEGER64)", true},
		{graph.NewVector("INTEGER64", []any{int64(1), int64(2)}), "VECTOR<INTEGER64>(3)", false},
		{graph.NewVector("FLOAT64", []any{float64(1), float64(2)}), "VECTOR<INTEGER64>", false},
		{graph.NewVector("INTEGER64", []any{int64(1)}), "VECTOR<INTEGER64>(2)", false},
		{[]any{int64(1), int64(2)}, "VECTOR", false},
		{[]any{true}, "VECTOR<FLOAT32>(1)", false},
		{[]any{float64(1)}, "VECTOR<UNKNOWN>(1)", false},
		{graph.NewVector("FLOAT64", []any{float64(1)}), "VECTOR<FLOAT64>", true},
	} {
		if got := matchesCypherVectorType(test.value, test.typ); got != test.want {
			t.Errorf("matchesCypherVectorType(%#v, %q) = %t, want %t", test.value, test.typ, got, test.want)
		}
	}
}

func TestTransactionAndSearchHelperEdges(t *testing.T) {
	node := &graph.Node{ID: 1, Props: graph.Properties{"name": "Ada"}}
	relationship := &graph.Relationship{ID: 2, Start: 1, End: 3, Type: "KNOWS", Props: graph.Properties{"since": int64(2020)}}
	if canonicalDisjointValue(node) != "node:1" || canonicalDisjointValue((*graph.Node)(nil)) != (*graph.Node)(nil) ||
		canonicalDisjointValue(relationship) != "relationship:2" || canonicalDisjointValue((*graph.Relationship)(nil)) != (*graph.Relationship)(nil) || canonicalDisjointValue("x") != "x" {
		t.Fatal("canonicalDisjointValue did not preserve entity identity semantics")
	}
	outer := []row{{"input": int64(1)}, {"input": int64(2)}}
	if rows := transactionalBatchRows(outer, nil, false); len(rows) != 2 || rows[0]["input"] != int64(1) {
		t.Fatalf("transactionalBatchRows(nil) = %#v", rows)
	}
	optional := transactionalBatchRows(outer, &Result{Columns: []string{"value"}}, true)
	if len(optional) != 2 || optional[0]["value"] != nil {
		t.Fatalf("optional transactionalBatchRows = %#v", optional)
	}
	projected := transactionalBatchRows(outer, &Result{Columns: []string{"value", "missing"}, Rows: [][]any{{"ok"}}}, false)
	if len(projected) != 1 || projected[0]["value"] != "ok" || projected[0]["missing"] != nil {
		t.Fatalf("projected transactionalBatchRows = %#v", projected)
	}
	raw := transactionalBatchRows(outer, &Result{Columns: []string{"value"}, Rows: [][]any{{"rendered"}}, RawRows: [][]any{{"wire"}}}, false)
	if raw[0]["value"] != "wire" {
		t.Fatalf("transactionalBatchRows did not preserve raw values: %#v", raw)
	}

	for _, entity := range []any{node, relationship} {
		if _, ok := searchEntityKey(entity); !ok {
			t.Errorf("searchEntityKey(%T) rejected entity", entity)
		}
	}
	for _, entity := range []any{(*graph.Node)(nil), (*graph.Relationship)(nil), "not an entity"} {
		if _, ok := searchEntityKey(entity); ok {
			t.Errorf("searchEntityKey(%#v) accepted invalid entity", entity)
		}
	}
	for _, value := range []any{int64(4), float64(2.5)} {
		if _, ok := numericFloat(value); !ok {
			t.Errorf("numericFloat(%T) rejected numeric", value)
		}
	}
	if _, ok := numericFloat("2"); ok {
		t.Error("numericFloat accepted a string")
	}
	if !sameSearchContext(row{"x": int64(1)}, row{"x": int64(1)}) || sameSearchContext(row{"x": 1}, row{"x": 2}) || sameSearchContext(row{"x": 1}, row{"y": 1}) || !sameSearchContext(nil, nil) {
		t.Error("sameSearchContext returned incorrect map equality results")
	}
	if got := searchCandidateLimit(graph.New(), node, 2, 3); got != 6 {
		t.Errorf("searchCandidateLimit(empty node graph) = %d, want 6", got)
	}
	g := graph.New()
	_, _ = g.AddNode(nil, nil)
	_, _ = g.AddNode(nil, nil)
	if got := searchCandidateLimit(g, relationship, 1, 2); got != 4 {
		t.Errorf("searchCandidateLimit(relationship graph) = %d, want 4", got)
	}
	if got := searchCandidateLimit(g, node, int(^uint(0)>>1), 10); got != int(^uint(0)>>1) {
		t.Errorf("searchCandidateLimit overflow = %d", got)
	}
	ctx := NewEvalCtx(g, nil)
	if got, err := searchBoundInt(ctx, nil, nil, "SEARCH SKIP"); err != nil || got != 0 {
		t.Errorf("default SEARCH SKIP = %d, %v", got, err)
	}
	if _, err := searchBoundInt(ctx, nil, nil, "SEARCH LIMIT"); err == nil {
		t.Error("missing SEARCH LIMIT was accepted")
	}
	if got, err := searchBoundInt(ctx, nil, LitExpr{Val: int64(3)}, "SEARCH LIMIT"); err != nil || got != 3 {
		t.Errorf("SEARCH LIMIT = %d, %v", got, err)
	}
	for _, expression := range []Expr{LitExpr{Val: int64(-1)}, LitExpr{Val: "bad"}} {
		if _, err := searchBoundInt(ctx, nil, expression, "SEARCH LIMIT"); err == nil {
			t.Errorf("invalid SEARCH LIMIT %#v was accepted", expression)
		}
	}
}

func TestProjectionOrderHelperVariants(t *testing.T) {
	if got := appendUniqueColumn([]string{"a", "b"}, "a"); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatalf("appendUniqueColumn duplicate = %#v", got)
	}
	if got := appendUniqueColumn([]string{"a"}, "c"); !reflect.DeepEqual(got, []string{"a", "c"}) {
		t.Fatalf("appendUniqueColumn new = %#v", got)
	}
	if got := appendUniqueColumn([]string{"a"}, ""); !reflect.DeepEqual(got, []string{"a"}) {
		t.Fatalf("appendUniqueColumn empty = %#v", got)
	}
	order := &OrderClause{Items: []OrderItem{{Expr: VarExpr{Name: "first"}, Desc: true}, {Expr: VarExpr{Name: "second"}, Desc: true}}}
	projection := Projection{Items: []ReturnItem{{Expr: PropExpr{Target: VarExpr{Name: "n"}, Key: "a"}, Alias: "first"}, {Expr: PropExpr{Target: VarExpr{Name: "n"}, Key: "b"}, Alias: "second"}}, Order: order}
	variable, properties, desc, ok := projectionOrderedProjectedProperties(ReturnClause{Projection: projection}, map[string]projectedIndexProperty{"first": {property: "a"}, "second": {property: "b"}})
	if !ok || variable != "" || !reflect.DeepEqual(properties, []string{"a", "b"}) || !desc {
		t.Fatalf("projectionOrderedProjectedProperties = %q, %#v, %t, %t", variable, properties, desc, ok)
	}
	if _, _, _, ok := projectionOrderedProjectedProperties(DeleteClause{}, nil); ok {
		t.Fatal("projectionOrderedProjectedProperties accepted a non-projection clause")
	}
}

func TestAllReduceParserRejectsMalformedArguments(t *testing.T) {
	for _, query := range []string{
		`RETURN allReduce(= 0, x IN [1] | x, true)`,
		`RETURN allReduce(acc 0, x IN [1] | x, true)`,
		`RETURN allReduce(acc = , x IN [1] | x, true)`,
		`RETURN allReduce(acc = 0 x IN [1] | x, true)`,
		`RETURN allReduce(acc = 0, IN [1] | x, true)`,
		`RETURN allReduce(acc = 0, x [1] | x, true)`,
		`RETURN allReduce(acc = 0, x IN | x, true)`,
		`RETURN allReduce(acc = 0, x IN [1] x, true)`,
		`RETURN allReduce(acc = 0, x IN [1] | , true)`,
		`RETURN allReduce(acc = 0, x IN [1] | x true)`,
		`RETURN allReduce(acc = 0, x IN [1] | x, )`,
		`RETURN allReduce(acc = 0, x IN [1] | x, true`,
	} {
		if _, err := Parse(query); err == nil {
			t.Errorf("Parse(%q) unexpectedly succeeded", query)
		}
	}
}

func TestTypePredicateParserCompoundTypesAndErrors(t *testing.T) {
	for _, query := range []string{
		`RETURN 1 IS :: INTEGER`,
		`RETURN 1 IS :: ANY<INTEGER | STRING>`,
		`RETURN [] IS :: LIST<INTEGER NOT NULL>`,
		`RETURN [1.0] IS :: VECTOR<FLOAT64>(1)`,
		`RETURN 1 IS :: INTEGER | STRING OR false`,
	} {
		if _, err := Parse(query); err != nil {
			t.Errorf("Parse(%q): %v", query, err)
		}
	}
	for _, query := range []string{
		`RETURN 1 IS ::`,
		`RETURN 1 IS :: UNKNOWN_TYPE`,
		`RETURN 1 IS :: INTEGER NOT NULL | FLOAT`,
		`RETURN 1 IS :: INTEGER | FLOAT NOT NULL`,
		`RETURN 1 IS :: LIST`,
		`RETURN 1 IS :: LIST<UNKNOWN_TYPE>`,
		`RETURN 1 IS :: VECTOR<STRING>`,
		`RETURN 1 IS :: VECTOR<FLOAT32>(0)`,
	} {
		if _, err := Parse(query); err == nil {
			t.Errorf("Parse(%q) unexpectedly succeeded", query)
		}
	}
}

func TestTypePredicateTemporalZoneTypes(t *testing.T) {
	g := graph.New()
	for _, test := range []struct {
		query string
		want  any
	}{
		{`CYPHER 25 RETURN datetime('2026-10-01T12:00:00Z') IS :: TIMESTAMP WITH TIME ZONE`, true},
		{`CYPHER 25 RETURN localdatetime('2026-10-01T12:00:00') IS :: TIMESTAMP WITHOUT TIME ZONE`, true},
		{`CYPHER 25 RETURN time('12:00:00Z') IS :: TIME WITH TIME ZONE`, true},
		{`CYPHER 25 RETURN localtime('12:00:00') IS :: TIME WITHOUT TIME ZONE`, true},
		{`CYPHER 25 RETURN 1 IS :: TIMESTAMP WITH TIME ZONE`, false},
	} {
		query, err := Parse(test.query)
		if err != nil {
			t.Errorf("Parse(%q): %v", test.query, err)
			continue
		}
		result, err := Exec(g, query)
		if err != nil {
			t.Errorf("Exec(%q): %v", test.query, err)
			continue
		}
		if got := result.Rows[0][0]; got != test.want {
			t.Errorf("%s = %#v, want %#v", test.query, got, test.want)
		}
	}
	if _, err := Parse(`CYPHER 25 RETURN 1 IS :: TIMESTAMP`); err == nil || !strings.Contains(err.Error(), "invalid type predicate") {
		t.Fatalf("invalid TIMESTAMP predicate error = %v, want parse-time invalid-type error", err)
	}
}

func TestTemporalZoneContinuationChecks(t *testing.T) {
	cases := []struct {
		name      string
		source    string
		typeStart int
		want      bool
	}{
		{name: "valid time alias", source: "TIME WITH TIME ZONE", typeStart: 0, want: true},
		{name: "valid timestamp alias", source: "TIMESTAMP WITHOUT TIME ZONE", typeStart: 0, want: true},
		{name: "non-temporal type", source: "INTEGER WITH TIME ZONE", typeStart: 0},
		{name: "wrong continuation word", source: "TIME WITH ZONE TIME", typeStart: 0},
		{name: "wrong zone word", source: "TIME WITH TIME REGION", typeStart: 0},
		{name: "non-word continuation", source: "TIME WITH 1 ZONE", typeStart: 0},
		{name: "negative source offset", source: "TIME WITH TIME ZONE", typeStart: -1},
		{name: "source offset past end", source: "TIME WITH TIME ZONE", typeStart: 100},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			tokens, err := lex(test.source)
			if err != nil {
				t.Fatal(err)
			}
			p := &parser{src: test.source, toks: tokens, pos: 1}
			if got := p.isTemporalZoneContinuation(test.typeStart); got != test.want {
				t.Errorf("isTemporalZoneContinuation(%d) = %v, want %v", test.typeStart, got, test.want)
			}
		})
	}
}

func TestPropertiesFunctionCopiesGraphProperties(t *testing.T) {
	for _, element := range []any{
		&graph.Node{Props: graph.Properties{"n": int64(1)}},
		&graph.Relationship{Props: graph.Properties{"r": int64(2)}},
	} {
		got, err := fnProperties([]any{element})
		if err != nil {
			t.Fatalf("properties(%T): %v", element, err)
		}
		properties := got.(map[string]any)
		properties["mutated"] = true
		switch typed := element.(type) {
		case *graph.Node:
			if _, exists := typed.Props["mutated"]; exists {
				t.Fatal("properties(node) returned the live property map")
			}
		case *graph.Relationship:
			if _, exists := typed.Props["mutated"]; exists {
				t.Fatal("properties(relationship) returned the live property map")
			}
		}
	}
	mapValue := map[string]any{"x": int64(1)}
	if got, err := fnProperties([]any{mapValue}); err != nil || !reflect.DeepEqual(got, mapValue) {
		t.Errorf("properties(map) = %#v, %v", got, err)
	}
	if got, err := fnProperties([]any{nil}); err != nil || got != nil {
		t.Errorf("properties(null) = %#v, %v", got, err)
	}
	for _, args := range [][]any{{}, {"bad"}, {nil, nil}} {
		if _, err := fnProperties(args); err == nil {
			t.Errorf("properties(%#v) unexpectedly succeeded", args)
		}
	}
}

func TestSubqueryDetectionExpressionTraversal(t *testing.T) {
	subquery := SubqueryExpr{Kind: "exists"}
	for _, expression := range []Expr{
		subquery,
		ExistsExpr{Arg: subquery},
		PropExpr{Target: subquery},
		IndexExpr{Target: LitExpr{Val: []any{}}, Index: subquery},
		SliceExpr{Target: LitExpr{Val: []any{}}, From: subquery},
		ListExpr{Elems: []Expr{subquery}},
		MapExpr{Vals: []Expr{subquery}},
		MapProjectionExpr{Source: LitExpr{Val: map[string]any{}}, Entries: []MapProjectionEntry{{Expr: subquery}}},
		ListCompExpr{In: LitExpr{Val: []any{}}, Where: subquery},
		PatternCompExpr{},
		CaseExpr{Whens: []CaseWhen{{When: subquery}}},
		BinExpr{L: LitExpr{Val: 1}, R: subquery},
		UnExpr{X: subquery},
		CallExpr{Args: []Expr{subquery}},
		PredCallExpr{List: LitExpr{Val: []any{}}, Where: subquery},
		ReduceExpr{Init: LitExpr{Val: 0}, List: LitExpr{Val: []any{}}, Body: subquery},
		AllReduceExpr{Init: LitExpr{Val: 0}, List: LitExpr{Val: []any{}}, Step: LitExpr{Val: 0}, Predicate: subquery},
		LabeledExpr{Value: LitExpr{Val: nil}, Expr: LabelExpr{Op: "dynamic", Dynamic: subquery}},
	} {
		if !expressionContainsSubquery(expression) {
			t.Errorf("expressionContainsSubquery(%T) = false", expression)
		}
	}
	if expressionContainsSubquery(LitExpr{Val: 1}) || labelExprContainsSubquery(LabelExpr{Op: "name", Name: "Person"}) {
		t.Error("literal/name label expression unexpectedly contains a subquery")
	}
}

func TestProfileUnionAndClauseEntryPoints(t *testing.T) {
	query := mustParse(t, `PROFILE RETURN 1 AS value UNION ALL RETURN 2 AS value`)
	result, err := Exec(graph.New(), query)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result.Rows, [][]any{{int64(1)}, {int64(2)}}) {
		t.Fatalf("PROFILE UNION ALL rows = %#v", result.Rows)
	}
	if result.Profile["operatorType"] != "UnionAll" {
		t.Fatalf("PROFILE UNION ALL profile = %#v", result.Profile)
	}
	if args, ok := result.Profile["args"].(map[string]any); !ok || args["EstimatedRows"] != result.Profile["estimatedRows"] {
		t.Fatalf("PROFILE UNION ALL estimated row argument = %#v profile=%#v", args, result.Profile)
	}
	if children, ok := result.Profile["children"].([]any); !ok || len(children) != 2 {
		t.Fatalf("PROFILE UNION ALL children = %#v", result.Profile["children"])
	}
	standalone, err := execOn(graph.New(), mustParse(t, `RETURN 1 AS value`), nil)
	if err != nil || !reflect.DeepEqual(standalone.Rows, [][]any{{int64(1)}}) {
		t.Fatalf("execOn = %#v, %v", standalone, err)
	}
	clauses, err := execClauses(graph.New(), []Clause{ReturnClause{Projection: Projection{Items: []ReturnItem{{Expr: LitExpr{Val: int64(2)}, Alias: "value"}}}}}, nil)
	if err != nil || !reflect.DeepEqual(clauses.Rows, [][]any{{int64(2)}}) {
		t.Fatalf("execClauses = %#v, %v", clauses, err)
	}
}

func TestUnionDistinctIsExplicitInBothLanguages(t *testing.T) {
	queryText := `CYPHER 25 RETURN 1 AS value UNION DISTINCT RETURN 1 AS value UNION DISTINCT RETURN 2 AS value`
	query := mustParse(t, queryText)
	if query.RequiresCypher25 || query.Union == nil || query.UnionAll {
		t.Fatalf("UNION DISTINCT parse metadata = %#v", query)
	}
	for _, prefix := range []string{"EXPLAIN ", "PROFILE ", ""} {
		result, err := Exec(graph.New(), mustParse(t, prefix+queryText))
		if err != nil {
			t.Fatalf("%s: %v", prefix, err)
		}
		if prefix == "EXPLAIN " {
			if result.Plan["operatorType"] != "Union" {
				t.Fatalf("EXPLAIN UNION DISTINCT operator = %#v", result.Plan)
			}
			continue
		}
		if prefix == "PROFILE " && result.Profile["operatorType"] != "Union" {
			t.Fatalf("PROFILE UNION DISTINCT operator = %#v", result.Profile)
		}
		if want := [][]any{{int64(1)}, {int64(2)}}; !reflect.DeepEqual(result.Rows, want) {
			t.Fatalf("%s UNION DISTINCT rows = %#v, want %#v", prefix, result.Rows, want)
		}
	}
	for _, legacy := range []string{
		`RETURN 1 AS value UNION DISTINCT RETURN 1 AS value`,
		`CYPHER 5 RETURN 1 AS value UNION DISTINCT RETURN 1 AS value`,
	} {
		if result, err := Exec(graph.New(), mustParse(t, legacy)); err != nil || !reflect.DeepEqual(result.Rows, [][]any{{int64(1)}}) {
			t.Errorf("Cypher 5 UNION DISTINCT %q = %#v, %v", legacy, result, err)
		}
	}
	query = mustParse(t, `RETURN 1 AS value UNION DISTINCT RETURN 1 AS value`)
	result, err := ExecParams(graph.New(), query, Params{CypherVersionParam: "25"})
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{int64(1)}}) {
		t.Fatalf("database-default Cypher 25 UNION DISTINCT = %#v, err=%v", result, err)
	}
	for _, mixed := range []struct {
		query         string
		want          [][]any
		outerOperator string
		innerOperator string
	}{
		{
			query:         `CYPHER 25 { RETURN 1 AS value UNION DISTINCT RETURN 2 AS value } UNION ALL RETURN 3 AS value`,
			want:          [][]any{{int64(1)}, {int64(2)}, {int64(3)}},
			outerOperator: "UnionAll",
			innerOperator: "Union",
		},
		{
			query:         `CYPHER 25 { RETURN 1 AS value UNION ALL RETURN 1 AS value } UNION DISTINCT RETURN 2 AS value`,
			want:          [][]any{{int64(1)}, {int64(2)}},
			outerOperator: "Union",
			innerOperator: "UnionAll",
		},
	} {
		result, err := Exec(graph.New(), mustParse(t, mixed.query))
		if err != nil || !reflect.DeepEqual(result.Rows, mixed.want) {
			t.Errorf("mixed grouped UNION query %q = %#v, err=%v; want %#v", mixed.query, result, err, mixed.want)
		}
		for _, prefix := range []string{"EXPLAIN ", "PROFILE "} {
			planned, err := Exec(graph.New(), mustParse(t, prefix+mixed.query))
			if err != nil {
				t.Errorf("%s%s: %v", prefix, mixed.query, err)
				continue
			}
			root := planned.Plan
			if prefix == "PROFILE " {
				root = planned.Profile
			}
			if root["operatorType"] != mixed.outerOperator {
				t.Errorf("%s grouped mixed UNION root = %#v, want %s", prefix, root, mixed.outerOperator)
				continue
			}
			children, _ := root["children"].([]any)
			if len(children) != 2 {
				t.Errorf("%s grouped mixed UNION children = %#v", prefix, children)
				continue
			}
			left, _ := children[0].(map[string]any)
			if left["operatorType"] != mixed.innerOperator {
				t.Errorf("%s grouped inner UNION = %#v, want %s", prefix, left, mixed.innerOperator)
			}
			if prefix == "PROFILE " {
				if root["rows"] != int64(len(mixed.want)) || left["rows"] != int64(2) {
					t.Errorf("PROFILE grouped UNION actual rows: outer=%v inner=%v, want outer=%d inner=2", root["rows"], left["rows"], len(mixed.want))
				}
				var checkProfiledLeaves func(map[string]any)
				checkProfiledLeaves = func(operator map[string]any) {
					if operator["operatorType"] == "ProduceResults" {
						for _, key := range []string{"rows", "time", "dbHits"} {
							if _, ok := operator[key]; !ok {
								t.Errorf("PROFILE grouped UNION leaf lacks %s counter: %#v", key, operator)
							}
						}
					}
					nested, _ := operator["children"].([]any)
					for _, child := range nested {
						if childOperator, ok := child.(map[string]any); ok {
							checkProfiledLeaves(childOperator)
						}
					}
				}
				checkProfiledLeaves(root)
			}
		}
	}
}

func TestMergeUnionResultsValidatesAndMergesTypedRows(t *testing.T) {
	left := &Result{
		Columns: []string{"value"}, Rows: [][]any{{int64(1)}, {int64(1)}},
		RawRows: [][]any{{int64(10)}, {int64(11)}},
		Plan:    map[string]any{"estimatedRows": float64(2)},
		Profile: map[string]any{"time": int64(3), "dbHits": int64(4)},
	}
	right := &Result{
		Columns: []string{"value"}, Rows: [][]any{{int64(1)}, {int64(2)}},
		RawRows: [][]any{{int64(12)}, {int64(13)}},
		Plan:    map[string]any{"estimatedRows": float64(2)},
		Profile: map[string]any{"time": int64(5), "dbHits": int64(6)},
	}
	distinct, err := MergeUnionResults(left, right, false)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(distinct.Rows, [][]any{{int64(1)}, {int64(2)}}) || !reflect.DeepEqual(distinct.RawRows, [][]any{{int64(10)}, {int64(13)}}) {
		t.Fatalf("UNION rows/raw rows = %#v / %#v", distinct.Rows, distinct.RawRows)
	}
	if distinct.Plan["operatorType"] != "Union" || distinct.Profile["operatorType"] != "Union" || distinct.Profile["time"] != int64(8) || distinct.Profile["dbHits"] != int64(10) {
		t.Fatalf("UNION plan/profile = %#v / %#v", distinct.Plan, distinct.Profile)
	}
	all, err := MergeUnionResults(left, right, true)
	if err != nil || len(all.Rows) != 4 || all.Plan["operatorType"] != "UnionAll" || all.Profile["operatorType"] != "UnionAll" {
		t.Fatalf("UNION ALL result = %#v, %v", all, err)
	}
	for _, tc := range []struct {
		right   *Result
		message string
	}{
		{right: &Result{Columns: []string{"a", "b"}}, message: "same number"},
		{right: &Result{Columns: []string{"other"}}, message: "same column names"},
	} {
		if _, err := MergeUnionResults(&Result{Columns: []string{"value"}}, tc.right, false); err == nil || !strings.Contains(err.Error(), tc.message) {
			t.Errorf("UNION mismatch error = %v, want %q", err, tc.message)
		}
	}
}

func TestHasPreflightSafeWriteProcedureTraversesQuery(t *testing.T) {
	if HasPreflightSafeWriteProcedure(nil) || HasPreflightSafeWriteProcedure(&Query{}) {
		t.Fatal("empty query reported a preflight-safe write procedure")
	}
	parse := func(query string) *Query {
		t.Helper()
		parsed, err := Parse(query)
		if err != nil {
			t.Fatalf("Parse(%q): %v", query, err)
		}
		return parsed
	}
	for _, query := range []string{
		`CALL db.createNode("Person", "Ada")`,
		`CALL { CALL db.createNode("Person", "Ada") }`,
		`FOREACH (x IN [] | CALL db.createNode("Person", x))`,
		`RETURN 0 UNION CALL db.createNode("Person", "Ada")`,
	} {
		if !HasPreflightSafeWriteProcedure(parse(query)) {
			t.Errorf("preflight-safe built-in not detected in %q", query)
		}
	}
	for _, query := range []string{
		`RETURN 1`,
		`CALL db.labels()`,
		`CALL missing.procedure()`,
		`CALL dbms.listConfig()`,
	} {
		if HasPreflightSafeWriteProcedure(parse(query)) {
			t.Errorf("query with no eligible preflight-safe write was reported in %q", query)
		}
	}
}

func TestDescribeQueryProfileAcceptsOptionalParameters(t *testing.T) {
	query := mustParse(t, `MATCH (n:Person) WHERE n.name = $name RETURN n.name AS name`)
	graphValue := graph.New()
	if _, err := graphValue.AddNode([]string{"Person"}, graph.Properties{"name": "Ada"}); err != nil {
		t.Fatal(err)
	}
	withoutParams := describeQueryProfile(graphValue, query, nil, 0, 3)
	withParams := describeQueryProfile(graphValue, query, nil, 1, 7, Params{"name": "Ada"})
	if withoutParams["operatorType"] != "ProduceResults" {
		t.Fatalf("profile without params = %#v", withoutParams)
	}
	if withParams["operatorType"] != "ProduceResults" || withParams["estimatedRows"] == nil {
		t.Fatalf("profile with params = %#v", withParams)
	}
}
