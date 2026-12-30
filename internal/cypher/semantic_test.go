package cypher

import (
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// Semantic analyzer tests: cover the compile-time error branches plus the
// valid paths that must NOT be rejected.

func TestSemanticUndefinedVariable(t *testing.T) {
	g := fixture(t)
	cases := []string{
		`RETURN foo`,
		`MATCH (n) RETURN n.x + missing`,
		`MATCH (n) WHERE n.x = missing RETURN n`,
		`MATCH (n) SET n.x = missing`,
		`MATCH (n) DELETE missing`,
		`MATCH (n) RETURN [x IN [1] | missing]`,
		`RETURN all(x IN [1] WHERE missing)`,
		`MATCH (n) RETURN reduce(acc = 0, x IN [1] | acc + missing)`,
		`MATCH (n:Person) WHERE missing:Label RETURN n`,
		`MATCH (n) WITH n WHERE n.x > missing RETURN n`,
	}
	for _, q := range cases {
		if err := runErr(t, g, q); err == nil {
			t.Fatalf("expected undefined-variable error for %q", q)
		}
	}
}

func TestSemanticValidPathsNotRejected(t *testing.T) {
	g := fixture(t)
	cases := []string{
		`MATCH (n) RETURN n`,
		`MATCH (n) RETURN n.x`,
		`MATCH (n) RETURN [x IN [1,2] | x * 2]`,
		`MATCH (n) RETURN reduce(acc = 0, x IN [1,2] | acc + x)`,
		`MATCH (n) RETURN all(x IN [1,2] WHERE x > 0)`,
		`MATCH (n) RETURN any(x IN [1,2] WHERE x > 0)`,
		`MATCH (n) WHERE n:Person RETURN n`,
		`MATCH (n) RETURN {a: n.x, b: [1,2][0]}`,
		`MATCH (n) WHERE EXISTS { MATCH (n) } RETURN n`,
		`MATCH (n) RETURN count(*)`,
		`MATCH (n) WITH n.x AS x, count(*) AS c RETURN x, c`,
		`MATCH (n) RETURN n.x AS x ORDER BY x`,
		`MATCH (n) RETURN DISTINCT n.x ORDER BY n.x`,
		`MATCH (n) RETURN DISTINCT n.x AS x ORDER BY n.x`,
		`MATCH p = (n)-->(m) RETURN length(p)`,
		`MATCH (n) WITH n MATCH (n)-->(m) RETURN m`,
	}
	for _, q := range cases {
		if err := runErr(t, g, q); err != nil {
			t.Fatalf("unexpected error for valid %q: %v", q, err)
		}
	}
}

func TestSemanticDistinctOrderByOnlyUsesProjectedExpressions(t *testing.T) {
	g := fixture(t)
	for _, query := range []string{
		`MATCH (n) RETURN DISTINCT n.x ORDER BY n.x`,
		`MATCH (n) RETURN DISTINCT n.x AS x ORDER BY n.x`,
	} {
		if err := runErr(t, g, query); err != nil {
			t.Errorf("projected DISTINCT ordering %q rejected: %v", query, err)
		}
	}
	for _, query := range []string{
		`MATCH (n) RETURN DISTINCT n.x ORDER BY n.y`,
		`MATCH (n) RETURN DISTINCT n.x AS x ORDER BY n.y`,
	} {
		if err := runErr(t, g, query); err == nil {
			t.Errorf("unprojected DISTINCT ordering %q was accepted", query)
		}
	}
}

func TestReturnDistinctOrderBySourceExpressionExecutes(t *testing.T) {
	g := graph.New()
	for _, group := range []int64{2, 1, 2, 0} {
		if _, err := g.AddNode([]string{"Person"}, graph.Properties{"grp": group}); err != nil {
			t.Fatal(err)
		}
	}
	for _, query := range []string{
		`MATCH (n:Person) RETURN DISTINCT n.grp ORDER BY n.grp`,
		`MATCH (n:Person) RETURN DISTINCT n.grp AS grp ORDER BY n.grp`,
	} {
		result, err := Exec(g, mustParseT(t, query))
		if err != nil {
			t.Fatalf("execute %q: %v", query, err)
		}
		if len(result.Rows) != 3 || result.Rows[0][0] != int64(0) || result.Rows[1][0] != int64(1) || result.Rows[2][0] != int64(2) {
			t.Errorf("%q rows = %#v, want ordered distinct groups 0, 1, 2", query, result.Rows)
		}
	}
}

func TestSemanticRejectsMapAdditionAsSyntaxTypeMismatch(t *testing.T) {
	for _, query := range []string{
		`RETURN {outer: {left: 1}} + {outer: {right: 2}}`,
		`WITH {a: 1} AS left, {b: 2} AS right RETURN left + right`,
	} {
		err := runErr(t, graph.New(), query)
		if err == nil || !strings.Contains(err.Error(), "Type mismatch: expected List<T> but was Map") {
			t.Errorf("map addition error = %v for %q; want a static type mismatch", err, query)
		}
	}
	_, err := ExecParams(graph.New(), mustParse(t, `RETURN $left + $right`), Params{
		"left": map[string]any{"a": int64(1)}, "right": map[string]any{"b": int64(2)},
	})
	if err == nil || !strings.Contains(err.Error(), "Type mismatch: expected List<T> but was Map") {
		t.Fatalf("map parameter addition error = %v; want a runtime type mismatch", err)
	}
}

func TestSemanticRejectsKnownInvalidAdditionTypes(t *testing.T) {
	for _, query := range []string{
		`RETURN true + 1`,
		`RETURN {a: 1} + 1`,
		`RETURN 1 + {a: 1}`,
		`RETURN "value=" + {a: 1}`,
		`RETURN {a: 1} + "value="`,
	} {
		err := runErr(t, graph.New(), query)
		if err == nil || !strings.Contains(err.Error(), "Type mismatch:") {
			t.Errorf("addition error = %v for %q; want static type mismatch", err, query)
		}
	}
}

func TestSemanticRejectsNonBooleanLogicalOperandsAtCompileTime(t *testing.T) {
	for _, query := range []string{
		`RETURN 123 OR true`,
		`RETURN true OR []`,
		`RETURN false AND [null]`,
		`RETURN {} XOR false`,
		`RETURN true XOR [false]`,
	} {
		if err := AnalyzeQuery(mustParseT(t, query)); err == nil {
			t.Errorf("AnalyzeQuery accepted statically non-boolean logical operand in %q", query)
		}
	}
	for _, query := range []string{
		`RETURN true OR null`,
		`RETURN false AND null`,
		`RETURN true XOR false`,
		`RETURN true OR $unknown`,
		`UNWIND [true, false, null] AS a UNWIND [true, false, null] AS b RETURN a AND b, a OR b, a XOR b`,
	} {
		if err := AnalyzeQuery(mustParseT(t, query)); err != nil {
			t.Errorf("AnalyzeQuery rejected valid/unknown logical operand in %q: %v", query, err)
		}
	}
}

func TestStaticPropertyAccessTypeCheckingAcrossCaseBranches(t *testing.T) {
	g := fixture(t)
	for _, query := range []string{
		`WITH "2024-08-05" AS date, "string" AS kind RETURN CASE kind WHEN "string" THEN date WHEN "date" THEN datetime({year: date.year, month: date.month, day: date.day}) ELSE date END`,
		`WITH 1 AS value RETURN value.foo`,
		`WITH true AS value RETURN value.foo`,
		`WITH [1, 2] AS value RETURN value.foo`,
	} {
		if err := runErr(t, g, query); err == nil {
			t.Errorf("expected static property-access type error for %q", query)
		}
	}

	for _, query := range []string{
		`WITH {year: 2024} AS value RETURN value.year`,
		`RETURN date("2024-08-05").year`,
		`RETURN null.foo`,
	} {
		if err := runErr(t, g, query); err != nil {
			t.Errorf("unexpected error for property-capable or unknown value in %q: %v", query, err)
		}
	}

	for _, test := range []struct {
		name        string
		withHeaders bool
		wantType    string
		wantPropErr bool
	}{
		{"header row is a map", true, "MAP", false},
		{"headerless row is a list", false, "LIST<STRING>", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			scope := newSemScope()
			clause := LoadCSVClause{URL: LitExpr{Val: "file:///unused.csv"}, WithHeaders: test.withHeaders, As: "row"}
			if err := analyzeClause(scope, clause); err != nil {
				t.Fatal(err)
			}
			if got := inferStaticCypherType(scope, VarExpr{Name: "row"}); got != test.wantType {
				t.Fatalf("LOAD CSV row type = %q, want %q", got, test.wantType)
			}
			err := checkExpr(scope, PropExpr{Target: VarExpr{Name: "row"}, Key: "name"})
			if (err != nil) != test.wantPropErr {
				t.Fatalf("property check error = %v, wantError %t", err, test.wantPropErr)
			}
		})
	}
}

func TestStaticCypherTypeInferenceForAllReduce(t *testing.T) {
	scope := newSemScope()
	scope.vars["integer"] = semVar{kind: "value", cypherType: "INTEGER"}
	integer := LitExpr{Val: int64(1)}
	stringValue := LitExpr{Val: "one"}
	floatValue := LitExpr{Val: float64(1)}
	cases := []struct {
		name string
		expr Expr
		want string
	}{
		{"null literal", LitExpr{}, "NULL"},
		{"boolean literal", LitExpr{Val: true}, "BOOLEAN"},
		{"integer literal", integer, "INTEGER"},
		{"float literal", floatValue, "FLOAT"},
		{"string literal", stringValue, "STRING"},
		{"literal map", LitExpr{Val: map[string]any{"x": int64(1)}}, "MAP"},
		{"literal list", LitExpr{Val: []any{int64(1), nil}}, "LIST<ANY>"},
		{"empty literal list", LitExpr{Val: []any{}}, "LIST<ANY>"},
		{"map literal", MapExpr{}, "MAP"},
		{"unknown variable", VarExpr{Name: "missing"}, ""},
		{"typed variable", VarExpr{Name: "integer"}, "INTEGER"},
		{"function with fixed string return", CallExpr{Name: "toString", Args: []Expr{integer}}, "STRING"},
		{"function with fixed integer return", CallExpr{Name: "size", Args: []Expr{stringValue}}, "INTEGER"},
		{"function with aliased temporal return", CallExpr{Name: "localtime"}, "TIME"},
		{"function with several return types", CallExpr{Name: "abs", Args: []Expr{integer}}, "INTEGER | FLOAT"},
		{"empty list literal", ListExpr{}, "LIST<ANY>"},
		{"homogeneous list literal", ListExpr{Elems: []Expr{integer, LitExpr{Val: int64(2)}}}, "LIST<INTEGER>"},
		{"heterogeneous list literal", ListExpr{Elems: []Expr{integer, stringValue}}, "LIST<INTEGER | STRING>"},
		{"unknown list member", ListExpr{Elems: []Expr{integer, ParamExpr{Name: "item"}}}, "LIST<ANY>"},
		{"typed list comprehension", ListCompExpr{Var: "item", In: ListExpr{Elems: []Expr{integer}}, Result: VarExpr{Name: "item"}}, "LIST<INTEGER>"},
		{"typed function list comprehension", ListCompExpr{Var: "item", In: CallExpr{Name: "range", Args: []Expr{integer, integer}}, Result: VarExpr{Name: "item"}}, "LIST<INTEGER>"},
		{"function list result comprehension", ListCompExpr{Var: "item", In: ListExpr{Elems: []Expr{integer}}, Result: CallExpr{Name: "toString", Args: []Expr{VarExpr{Name: "item"}}}}, "LIST<STRING>"},
		{"unknown-source comprehension", ListCompExpr{Var: "item", In: ParamExpr{Name: "items"}, Result: VarExpr{Name: "item"}}, "LIST<ANY>"},
		{"unknown-result comprehension", ListCompExpr{Var: "item", In: ListExpr{Elems: []Expr{integer}}, Result: PropExpr{Target: VarExpr{Name: "item"}, Key: "age"}}, "LIST<ANY>"},
		{"map comprehension", MapCompExpr{ValueVar: "item", In: ListExpr{Elems: []Expr{integer}}, Key: stringValue, Value: VarExpr{Name: "item"}}, "MAP"},
		{"map projection", MapProjectionExpr{}, "MAP"},
		{"comparison", BinExpr{Op: "=", L: integer, R: floatValue}, "BOOLEAN"},
		{"string concatenation", BinExpr{Op: "+", L: stringValue, R: stringValue}, "STRING"},
		{"list concatenation", BinExpr{Op: "+", L: ListExpr{Elems: []Expr{integer}}, R: ListExpr{Elems: []Expr{integer}}}, "LIST<INTEGER>"},
		{"mismatched list concatenation", BinExpr{Op: "+", L: ListExpr{Elems: []Expr{integer}}, R: ListExpr{Elems: []Expr{stringValue}}}, "LIST<ANY>"},
		{"integer addition", BinExpr{Op: "+", L: integer, R: integer}, "INTEGER"},
		{"numeric promotion", BinExpr{Op: "+", L: integer, R: floatValue}, "FLOAT"},
		{"integer division", BinExpr{Op: "/", L: integer, R: integer}, "INTEGER"},
		{"power", BinExpr{Op: "^", L: integer, R: integer}, "FLOAT"},
		{"string and integer concatenation", BinExpr{Op: "+", L: integer, R: stringValue}, "STRING"},
		{"logical negation", UnExpr{Op: "NOT", X: LitExpr{Val: true}}, "BOOLEAN"},
		{"unary minus", UnExpr{Op: "-", X: integer}, "INTEGER"},
		{"unknown unary", UnExpr{Op: "??", X: integer}, ""},
		{"case null branch", CaseExpr{Whens: []CaseWhen{{Then: LitExpr{}}}, Else: integer}, ""},
		{"case union", CaseExpr{Whens: []CaseWhen{{Then: integer}}, Else: stringValue}, "INTEGER | STRING"},
		{"case union in branches", CaseExpr{Whens: []CaseWhen{{Then: integer}, {Then: stringValue}}}, "INTEGER | STRING"},
		{"case unknown branch", CaseExpr{Whens: []CaseWhen{{Then: ParamExpr{Name: "choice"}}}, Else: integer}, ""},
		{"case unknown else", CaseExpr{Whens: []CaseWhen{{Then: integer}}, Else: ParamExpr{Name: "choice"}}, ""},
		{"unknown expression", PropExpr{Target: VarExpr{Name: "n"}, Key: "age"}, ""},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if got := inferStaticCypherType(scope, test.expr); got != test.want {
				t.Fatalf("inferStaticCypherType(%#v) = %q, want %q", test.expr, got, test.want)
			}
		})
	}
	listCases := []struct {
		name string
		expr Expr
		want string
	}{
		{"list expression", ListExpr{Elems: []Expr{integer, LitExpr{}}}, "ANY"},
		{"list parameter value", LitExpr{Val: []any{int64(1), int64(2)}}, "INTEGER"},
		{"list parameter with null", LitExpr{Val: []any{int64(1), nil}}, "ANY"},
		{"empty list", ListExpr{}, "ANY"},
		{"heterogeneous list", ListExpr{Elems: []Expr{integer, stringValue}}, "ANY"},
		{"unknown list member", ListExpr{Elems: []Expr{integer, ParamExpr{Name: "item"}}}, "ANY"},
		{"non-list literal", stringValue, ""},
		{"computed list", BinExpr{Op: "+", L: ListExpr{Elems: []Expr{integer}}, R: ListExpr{Elems: []Expr{integer}}}, "INTEGER"},
	}
	for _, test := range listCases {
		t.Run("list source/"+test.name, func(t *testing.T) {
			if got := inferStaticListElementType(scope, test.expr); got != test.want {
				t.Fatalf("inferStaticListElementType(%#v) = %q, want %q", test.expr, got, test.want)
			}
		})
	}
	if got := mergeStaticCypherTypes("STRING", "INTEGER"); got != "INTEGER | STRING" {
		t.Fatalf("mergeStaticCypherTypes() = %q", got)
	}
	if got := mergeStaticCypherTypes("LIST<INTEGER | STRING>", "LIST<FLOAT>"); got != "LIST<FLOAT> | LIST<INTEGER | STRING>" {
		t.Fatalf("mergeStaticCypherTypes() split a nested list union: %q", got)
	}
	if got := mergeStaticCypherTypes("INTEGER | STRING", "FLOAT"); got != "FLOAT | INTEGER | STRING" {
		t.Fatalf("mergeStaticCypherTypes() did not merge top-level unions: %q", got)
	}
	for _, test := range []struct {
		description string
		want        string
	}{
		{"STRING?", "STRING"},
		{"LOCAL TIME", "TIME"},
		{"ZONED DATETIME", "DATETIME"},
		{"INTEGER | FLOAT", "INTEGER | FLOAT"},
		{"LIST<ANY>", "LIST<ANY>"},
		{"ANY", ""},
		{"", ""},
	} {
		if got := normalizeStaticFunctionType(test.description); got != test.want {
			t.Errorf("normalizeStaticFunctionType(%q) = %q, want %q", test.description, got, test.want)
		}
	}
	gotFunctionTypes := staticFunctionReturnTypes([]FunctionInfo{
		{Name: "fixed", ReturnDescription: "STRING", IsBuiltIn: true},
		{Name: "FIXED", ReturnDescription: "STRING", IsBuiltIn: true},
		{Name: "ambiguous", ReturnDescription: "INTEGER", IsBuiltIn: true},
		{Name: "ambiguous", ReturnDescription: "FLOAT", IsBuiltIn: true},
		{Name: "unknown", ReturnDescription: "ANY", IsBuiltIn: true},
		{Name: "userOnly", ReturnDescription: "BOOLEAN", IsBuiltIn: false},
	})
	if len(gotFunctionTypes) != 1 || gotFunctionTypes["fixed"] != "STRING" {
		t.Fatalf("staticFunctionReturnTypes() = %#v, want only the unambiguous built-in return", gotFunctionTypes)
	}
}

func TestSemanticAggregatePlacement(t *testing.T) {
	g := fixture(t)
	for _, q := range []string{
		`MATCH (n) WHERE count(n) > 0 RETURN n`,
		`MATCH (n) RETURN [x IN [1] | count(*)]`,
		`MATCH (n) RETURN n ORDER BY max(n.x)`,
		`RETURN count(rand())`,
	} {
		if err := runErr(t, g, q); err == nil {
			t.Fatalf("expected aggregate-placement error for %q", q)
		}
	}
}

func TestSemanticTypeAndEntityErrors(t *testing.T) {
	g := fixture(t)
	for _, q := range []string{
		`MATCH (n) RETURN length(n)`,
		`MATCH ()-[r]->() RETURN length(r)`,
		`MATCH (r) RETURN type(r)`,
		`MATCH p = (a)-[*]->(b) RETURN size(p)`,
		`MATCH (n) DELETE 1 + 1`,
		`MATCH (n) DELETE 5`,
		`MATCH (n) DELETE n:Label`,
		`MATCH (n) SET n.prop = head(nodes(head((n)-[:R]->()))).foo`,
		`MATCH (n) WHERE (n) RETURN n`,
		`MATCH r = (n)-[*]->() WHERE r.name = 'x' RETURN r`,
		`MATCH (n) WITH [n] AS l MATCH (l)-->(m) RETURN m`,
		`MATCH (n) WHERE exists { MATCH (n)-->(m) SET m.x = 1 } RETURN n`,
		`CREATE (a), (b) MERGE (a)-[r]->(b)`,
	} {
		if err := runErr(t, g, q); err == nil {
			t.Fatalf("expected error for %q", q)
		}
	}
}

func TestSemanticRebindingErrors(t *testing.T) {
	g := fixture(t)
	for _, q := range []string{
		`MATCH (a) CREATE (a)`,
		`MATCH (a) CREATE (a {name: 'x'})`,
		`MATCH ()-[r]->() CREATE ()-[r]->()`,
		`MATCH (a) MERGE (a)`,
		`MATCH (a)-[r]->(b) MERGE (a)-[r]->(b)`,
		`CREATE (n:Foo)-[:T1]->(), (n:Bar)-[:T2]->()`,
		`MATCH (a)-[r]->()-[r]->(a) RETURN r`,
		`MATCH () RETURN *`,
		`RETURN 1 AS a, 2 AS a`,
		`MATCH (a) WITH a, count(*)`,
		`RETURN foo(a)`,
	} {
		if err := runErr(t, g, q); err == nil {
			t.Fatalf("expected semantic error for %q", q)
		}
	}
}

func TestSemanticUnionErrors(t *testing.T) {
	g := fixture(t)
	for _, q := range []string{
		`RETURN 1 AS a UNION RETURN 2 AS b`,
		`RETURN 1 AS a UNION ALL RETURN 2 AS b`,
		`RETURN 1 UNION RETURN 2 UNION ALL RETURN 3`,
	} {
		if err := runErr(t, g, q); err == nil {
			t.Fatalf("expected union error for %q", q)
		}
	}
}

func TestSemanticValidCreateReuse(t *testing.T) {
	g := fixture(t)
	// Reusing a bound node as an anchor in CREATE is valid.
	res := run(t, g, `MATCH (a:Person) CREATE (a)-[:KNOWS]->(b:New {v:1}) RETURN a.name`)
	if res.RowCount() == 0 {
		t.Fatal("expected reuse to succeed")
	}
	// Reusing a bound node across CREATE patterns as a bare anchor is valid.
	if err := runErr(t, g, `MATCH (n:Person) CREATE (n)-[:A]->(), (n)-[:B]->()`); err != nil {
		t.Fatalf("unexpected error for bare-anchor reuse: %v", err)
	}
}

func TestSemanticIndexAndIndexing(t *testing.T) {
	g := fixture(t)
	// Indexing a non-list/map/string value fails at runtime.
	if err := runErrP(t, g, `RETURN $x[0]`, Params{"x": int64(100)}); err == nil {
		t.Fatal("expected indexing error for int")
	}
	// String indexing is a type error (Neo4j: expected List<T> but was String).
	if err := runErr(t, g, `RETURN "abc"[1]`); err == nil {
		t.Fatal("expected indexing error for string")
	}
}

func TestSemanticDeletedEntity(t *testing.T) {
	g := graph.New()
	_, _ = g.AddNode([]string{"A"}, map[string]any{"num": int64(0)})
	// Accessing a property/label of a deleted node errors.
	for _, q := range []string{
		`MATCH (n) DELETE n RETURN n.num`,
		`MATCH (n) DELETE n RETURN labels(n)`,
	} {
		if err := runErr(t, g, q); err == nil {
			t.Fatalf("expected deleted-entity error for %q", q)
		}
	}
}

func TestSemanticExprBranchCoverage(t *testing.T) {
	g := fixture(t)
	// Error branches inside each expression-node checkExpr case.
	for _, q := range []string{
		`MATCH (n) RETURN [1,2][missing..0]`,
		`MATCH (n) RETURN {a: missing}`,
		`RETURN CASE WHEN missing THEN 1 ELSE 0 END`,
		`MATCH (n) RETURN CASE n.x WHEN missing THEN 1 END`,
		`RETURN all(x IN missing WHERE x > 0)`,
		`RETURN reduce(acc = missing, x IN [1] | acc)`,
		`RETURN reduce(acc = 0, x IN missing | acc)`,
		`MATCH (n) DELETE n.x`,
		`MATCH (n) DELETE [n, missing]`,
		`MATCH (n) WITH n RETURN {a: n} AS m RETURN m`,
		`MATCH (n) RETURN [(n)-[r]->(m) WHERE missing | m]`,
		`MATCH (n) RETURN CASE missing WHEN 1 THEN 2 END`,
		`MATCH (n) RETURN CASE WHEN true THEN 1 ELSE missing END`,
		`MATCH (n) RETURN [1,2][0..missing]`,
		`CREATE (n {p: missing})`,
		`RETURN CASE n.x WHEN missing THEN 1 ELSE 0 END`,
		`MATCH (n) RETURN n.x ORDER BY missing`,
		`MATCH (n) RETURN [1,2][missing]`,
		`MATCH (n) RETURN [(n)-[r]->(m) | missing]`,
		`MATCH (n) WITH n WHERE n.x > missing RETURN n`,
		`RETURN missing[0]`,
		`MATCH (n) RETURN [1,2][missing..]`,
		`MATCH (n) RETURN [(n)-[r]->(m) WHERE missing | m]`,
		`MATCH (n) WHERE exists { MATCH (n) WHERE missing } RETURN n`,
	} {
		if err := runErr(t, g, q); err == nil {
			t.Fatalf("expected error for %q", q)
		}
	}
	// Valid queries exercising the same expression shapes (must not error).
	g2 := graph.New()
	for _, q := range []string{
		`MATCH (n) WITH {a: n} AS m RETURN m`,
		`RETURN size([1,2])`,
		`MATCH (n) WITH {a: n.name} AS m RETURN m`,
	} {
		if err := runErr(t, g, q); err != nil {
			t.Fatalf("unexpected error for valid %q: %v", q, err)
		}
	}
	// staticKind PropExpr branch: size() on a list-valued property.
	g3 := graph.New()
	_, _ = g3.AddNode([]string{}, map[string]any{"lst": []any{int64(1), int64(2)}})
	if err := runErr(t, g3, `MATCH (n) RETURN size(n.lst)`); err != nil {
		t.Fatalf("unexpected error for size(n.lst): %v", err)
	}
	// DELETE accepts a list of nodes (isDeletableExpr ListExpr branch).
	_, _ = g2.AddNode(nil, nil)
	if err := runErr(t, g2, `MATCH (n) DELETE [n]`); err != nil {
		t.Fatalf("unexpected error for valid DELETE [n]: %v", err)
	}
	// DELETE of a node-valued parameter (isDeletableExpr default branch).
	if err := runErrP(t, g2, `DELETE $p`, Params{"p": nil}); err != nil {
		t.Fatalf("unexpected error for DELETE $p: %v", err)
	}
}

func TestSemanticAmbiguousAggregation(t *testing.T) {
	g := fixture(t)
	// Mixing a non-grouped variable with an aggregate in a computed
	// expression is ambiguous.
	for _, q := range []string{
		`MATCH (me: Person)--(you: Person) RETURN me.age + count(you.age)`,
		`MATCH (me: Person)--(you: Person) RETURN me.age + you.age, me.age + you.age + count(*)`,
		`MATCH (me: Person)--(you: Person) WITH me.age + count(you.age) AS agg RETURN *`,
	} {
		if err := runErr(t, g, q); err == nil {
			t.Fatalf("expected ambiguous-aggregation error for %q", q)
		}
	}
	// Valid aggregations must not be rejected.
	for _, q := range []string{
		`MATCH (n) RETURN n.age, count(*)`,
		`MATCH (n) RETURN {a: n.age, b: collect(n.name)}`,
		`MATCH (n) RETURN count(*) + 1`,
	} {
		if err := runErr(t, g, q); err != nil {
			t.Fatalf("unexpected error for valid %q: %v", q, err)
		}
	}
}

func TestSemanticMergeNull(t *testing.T) {
	g := graph.New()
	if err := runErr(t, g, `MERGE ({num: null})`); err == nil {
		t.Fatal("expected merge null-prop error")
	}
	if err := runErr(t, g, `CREATE (a), (b) MERGE (a)-[r:X {num: null}]->(b)`); err == nil {
		t.Fatal("expected merge rel null-prop error")
	}
}

func TestSemanticArgTypeDefaults(t *testing.T) {
	// Direct coverage of staticKind PropExpr/default and inferredKind default.
	s := newSemScope()
	s.vars["n"] = semVar{kind: "node"}
	// staticKind(PropExpr) -> ""
	if staticKind(s, PropExpr{Target: VarExpr{Name: "n"}, Key: "lst"}) != "" {
		t.Fatal("staticKind prop")
	}
	// staticKind(non-Var/non-Prop) -> ""
	if staticKind(s, ListExpr{}) != "" {
		t.Fatal("staticKind default")
	}
	// inferredKind(MapExpr) -> "map" (a map is a non-node value type)
	if inferredKind(s, MapExpr{}) != "map" {
		t.Fatal("inferredKind map")
	}
	// checkArgTypes with a PropExpr argument (size) is valid.
	if err := checkArgTypes(s, CallExpr{Name: "size", Args: []Expr{PropExpr{Target: VarExpr{Name: "n"}, Key: "lst"}}}); err != nil {
		t.Fatalf("checkArgTypes: %v", err)
	}
	// checkArgTypes rejects type() on a statically-known node.
	if err := checkArgTypes(s, CallExpr{Name: "type", Args: []Expr{VarExpr{Name: "n"}}}); err == nil {
		t.Fatal("expected type() on node error")
	}
}

func TestSemanticDeleteIndexAndSlice(t *testing.T) {
	g := fixture(t)
	// Deleting a node indexed from a collected list is valid.
	if err := runErr(t, g, `MATCH (n:Person) WITH collect(n) AS ns DETACH DELETE ns[0]`); err != nil {
		t.Fatalf("unexpected error for DELETE ns[0]: %v", err)
	}
	if err := runErr(t, g, `MATCH (n:Person) WITH collect(n) AS ns DETACH DELETE ns[0..1]`); err != nil {
		t.Fatalf("unexpected error for DELETE ns[0..1]: %v", err)
	}
	// Deleting a literal is still invalid.
	if err := runErr(t, g, `MATCH (n) DELETE n.name`); err == nil {
		t.Fatal("expected error for DELETE n.name")
	}
}

func TestSemanticBranchFill(t *testing.T) {
	g := fixture(t)
	for _, q := range []string{
		`RETURN CASE n.age WHEN missing THEN 1 ELSE 2 END`,
		`RETURN CASE WHEN true THEN 1 ELSE missing END`,
		`MATCH (n) RETURN [(n)-->(m) WHERE missing | m]`,
		`MATCH (n) RETURN [x IN [1] WHERE missing | x]`,
		`MATCH (n) RETURN -n.age + count(*)`,
	} {
		if err := runErr(t, g, q); err == nil {
			t.Fatalf("expected error for %q", q)
		}
	}
	// Valid branches.
	for _, q := range []string{
		`MATCH (n) RETURN {a: collect(n)}`,
		`WITH {a: 1} AS m RETURN m`,
		`RETURN size([1,2])`,
		`MATCH (n) WITH n AS a WHERE n.age > 0 RETURN a`,
	} {
		if err := runErr(t, g, q); err != nil {
			t.Fatalf("unexpected error for valid %q: %v", q, err)
		}
	}
}

// TestStarProjectionNoVariables pins the Neo4j distinction between RETURN * and
// WITH * when no variables are in scope: RETURN * is an error, but WITH * is a
// legal row passthrough.
func TestStarProjectionNoVariables(t *testing.T) {
	g := fixture(t)
	if err := runErr(t, g, `MATCH () RETURN *`); err == nil {
		t.Fatalf("expected RETURN * to error when there are no variables in scope")
	}
	res := run(t, g, `WITH * RETURN 42 AS x`)
	if got := col(res, 0); len(got) != 1 || got[0] != int64(42) {
		t.Fatalf("WITH * passthrough: got %v want [42]", got)
	}
}
