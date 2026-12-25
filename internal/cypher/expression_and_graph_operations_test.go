package cypher

import (
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestEvalLogicalStrictBranches(t *testing.T) {
	g := fixture(t)
	cases := []string{
		`MATCH (n) WHERE true AND n.name RETURN n`, // right non-bool
		`MATCH (n) WHERE n.name OR false RETURN n`, // left non-bool
		`RETURN 5 XOR true`,                        // XOR left non-bool
		`RETURN true XOR 5`,                        // XOR right non-bool
	}
	for _, src := range cases {
		if err := runErr(t, g, src); err == nil {
			t.Fatalf("expected error for %q", src)
		}
	}
	for query, want := range map[string]any{
		`RETURN false AND (1 / 0 = 0)`: false,
		`RETURN true OR (1 / 0 = 0)`:   true,
	} {
		result := run(t, g, query)
		if got := col(result, 0); !reflect.DeepEqual(got, []any{want}) {
			t.Errorf("%q = %#v, want %#v", query, got, []any{want})
		}
	}
	if err := runErr(t, g, `RETURN null AND (1 / 0 = 0)`); err == nil {
		t.Fatal("null AND did not evaluate its right-hand operand")
	}
	if err := runErr(t, g, `RETURN false AND 42`); err == nil {
		t.Fatal("statically non-boolean AND operand was accepted despite short-circuit")
	}
}

func TestLogicalOperatorsPropagateNullFromUntypedUnwindLists(t *testing.T) {
	result, err := Exec(graph.New(), mustParse(t, `UNWIND [true, false, null] AS a UNWIND [true, false, null] AS b RETURN a, b, a AND b, a OR b, a XOR b`))
	if err != nil {
		t.Fatal(err)
	}
	want := [][]any{
		{true, true, true, true, false},
		{true, false, false, true, true},
		{true, nil, nil, true, nil},
		{false, true, false, true, true},
		{false, false, false, false, false},
		{false, nil, false, nil, nil},
		{nil, true, nil, true, nil},
		{nil, false, false, nil, nil},
		{nil, nil, nil, nil, nil},
	}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("three-valued logical results = %#v, want %#v", result.Rows, want)
	}
}

func TestNormalizeSupportsUnicodeForms(t *testing.T) {
	result, err := Exec(graph.New(), mustParse(t, `RETURN normalize("Å"), normalize("é", NFC), normalize("é", NFD), normalize("﹤", NFKC), normalize("﹤", NFKD)`))
	if err != nil {
		t.Fatal(err)
	}
	want := [][]any{{"Å", "é", "é", "<", "<"}}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("normalize Unicode forms = %#v, want %#v", result.Rows, want)
	}

	result, err = Exec(graph.New(), mustParse(t, `RETURN normalize(null, NFD)`))
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{nil}}) {
		t.Fatalf("normalize(null, NFD) = %#v, err=%v", result.Rows, err)
	}
	for _, query := range []string{`RETURN normalize("x", INVALID)`, `RETURN normalize("x", 1)`, `RETURN normalize("x", NFD, NFC)`} {
		if _, err := Exec(graph.New(), mustParse(t, query)); err == nil {
			t.Errorf("normalize accepted invalid form/arity: %s", query)
		}
	}
}

func TestRegexAndSliceBranches(t *testing.T) {
	g := fixture(t)
	// Invalid regex still errors.
	if err := runErr(t, g, `RETURN "a" =~ "["`); err == nil {
		t.Fatal("expected invalid regex error")
	}
	// Non-string operands yield null (Neo4j behavior), not an error.
	for _, q := range []string{
		`RETURN 5 =~ "a"`, `RETURN "a" =~ 5`, `RETURN 5 STARTS WITH "a"`,
		`RETURN "a" ENDS WITH 5`, `RETURN 5 CONTAINS "a"`,
	} {
		res := run(t, g, q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{nil}) {
			t.Fatalf("%q: got %v want null", q, got)
		}
	}
	// Slice clamping branches.
	res := run(t, g, `RETURN [1,2,3][-5..10]`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{[]any{int64(1), int64(2), int64(3)}}) {
		t.Fatalf("slice clamp: %v", got)
	}
	res = run(t, g, `RETURN [1,2,3][0..1]`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{[]any{int64(1)}}) {
		t.Fatalf("slice: %v", got)
	}
	// slice of non-list errors
	if err := runErr(t, g, `RETURN "abc"[1..2]`); err == nil {
		t.Fatal("expected slice-of-string error")
	}
}

func TestDistinctMapNodeKeys(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `RETURN DISTINCT {a:1}`)
	if res.RowCount() != 1 {
		t.Fatalf("distinct map: %d", res.RowCount())
	}
	// describe(rel) in an error message.
	if err := runErr(t, g, `MATCH ()-[r]->() RETURN toUpper(r)`); err == nil {
		t.Fatal("expected type error with rel operand")
	}
}

func TestExistsVariants(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `RETURN exists(5)`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{true}) {
		t.Fatalf("exists literal: %v", got)
	}
	res = run(t, g, `MATCH (n) RETURN exists(n.missing)`)
	if res.RowCount() != 4 {
		t.Fatalf("exists missing rows: %d", res.RowCount())
	}
	for _, v := range col(res, 0) {
		if v != false {
			t.Fatalf("exists missing: %v", col(res, 0))
		}
	}
}

func TestPatternComprehensionVariants(t *testing.T) {
	g := fixture(t)
	// with WHERE filter
	res := run(t, g, `MATCH (a {name:"Alice"}) RETURN [(a)-[:KNOWS]->(b) WHERE b.age > 28 | b.name]`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{[]any{"Carol"}}) {
		t.Fatalf("pattern comp where: %v", got)
	}
	// without result: returns paths
	res = run(t, g, `MATCH (a {name:"Bob"}) RETURN [(a)-[:LIKES]->(b)]`)
	if len(res.Rows) != 1 {
		t.Fatalf("pattern comp no-result: %v", res.Rows)
	}
	// comprehension over non-list errors
	if err := runErr(t, g, `MATCH (n) RETURN [x IN n | x]`); err == nil {
		t.Fatal("expected non-list comprehension error")
	}
}

func TestConversionFunctions(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `RETURN toInteger(3.7), toInteger("42"), toInteger(true), toInteger("abc")`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(3)}) {
		t.Fatalf("toInt int: %v", got)
	}
	if got := col(res, 1); !reflect.DeepEqual(got, []any{int64(42)}) {
		t.Fatalf("toInt string: %v", got)
	}
	if got := col(res, 2); !reflect.DeepEqual(got, []any{int64(1)}) {
		t.Fatalf("toInt bool: %v", got)
	}
	if got := col(res, 3); !reflect.DeepEqual(got, []any{nil}) {
		t.Fatalf("toInt bad: %v", got)
	}
	res = run(t, g, `RETURN toFloat(5), toFloat("2.5"), toFloat("x")`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{float64(5)}) {
		t.Fatalf("toFloat int: %v", got)
	}
	if got := col(res, 1); !reflect.DeepEqual(got, []any{float64(2.5)}) {
		t.Fatalf("toFloat str: %v", got)
	}
	if got := col(res, 2); !reflect.DeepEqual(got, []any{nil}) {
		t.Fatalf("toFloat bad: %v", got)
	}
	res = run(t, g, `RETURN toBoolean("true"), toBoolean("false"), toBoolean("x")`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{true}) {
		t.Fatalf("toBool true: %v", got)
	}
	if got := col(res, 1); !reflect.DeepEqual(got, []any{false}) {
		t.Fatalf("toBool false: %v", got)
	}
	if got := col(res, 2); !reflect.DeepEqual(got, []any{nil}) {
		t.Fatalf("toBool bad: %v", got)
	}
	// round with precision
	res = run(t, g, `RETURN round(3.14159, 2, "HALF_UP")`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{3.14}) {
		t.Fatalf("round precision: %v", got)
	}
}

func TestRoundSupportsNeo4jPrecisionModes(t *testing.T) {
	g := graph.New()
	for _, test := range []struct {
		mode string
		want []any
	}{
		{"UP", []any{1.3, -1.3, 1.3, -1.4}},
		{"DOWN", []any{1.2, -1.2, 1.2, -1.3}},
		{"CEILING", []any{1.3, -1.2, 1.3, -1.3}},
		{"FLOOR", []any{1.2, -1.3, 1.2, -1.4}},
		{"HALF_UP", []any{1.2, -1.3, 1.3, -1.4}},
		{"HALF_DOWN", []any{1.2, -1.3, 1.2, -1.3}},
		{"HALF_EVEN", []any{1.2, -1.3, 1.2, -1.4}},
	} {
		query := `RETURN round(1.249, 1, "` + test.mode + `"), round(-1.251, 1, "` + test.mode + `"), round(1.25, 1, "` + test.mode + `"), round(-1.35, 1, "` + test.mode + `")`
		result := run(t, g, query)
		for index, expected := range test.want {
			if got := col(result, index); !reflect.DeepEqual(got, []any{expected}) {
				t.Errorf("round mode %s column %d = %#v, want %#v", test.mode, index, got, expected)
			}
		}
	}
	result := run(t, g, `RETURN round(1.249, 1), round(-1.5), round(3.14159, 2.0, "HALF_UP"), round(1.0, null), round(1.0, 1, null), round(1.1, 0, "UP")`)
	for index, expected := range []any{1.2, -1.0, 3.14, nil, nil, 2.0} {
		if got := col(result, index); !reflect.DeepEqual(got, []any{expected}) {
			t.Errorf("round default/null column %d = %#v, want %#v", index, got, expected)
		}
	}
	if err := runErr(t, g, `RETURN round(1.2, 1, "UNKNOWN")`); err == nil {
		t.Fatal("round accepted an unknown rounding mode")
	}
}

func TestSizeLengthTypeBranches(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `CYPHER 25 RETURN size("abc"), cardinality({a:1})`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(3)}) {
		t.Fatalf("size string: %v", got)
	}
	if got := col(res, 1); !reflect.DeepEqual(got, []any{int64(1)}) {
		t.Fatalf("cardinality map: %v", got)
	}
	if err := runErr(t, g, `RETURN size({a:1})`); err == nil {
		t.Fatal("size(map) should be rejected; use cardinality(map)")
	}
	if err := runErr(t, g, `CYPHER 5 RETURN cardinality({a:1})`); err == nil {
		t.Fatal("cardinality() should be rejected in Cypher 5")
	}
	if err := runErr(t, g, `RETURN length("hello")`); err == nil {
		t.Fatal("length(string) should be rejected; use size(string)")
	}
	res = run(t, g, `CYPHER 25 RETURN size("é🙂"), character_length("é🙂")`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(2)}) {
		t.Fatalf("Unicode size: %v", got)
	}
	if got := col(res, 1); !reflect.DeepEqual(got, []any{int64(2)}) {
		t.Fatalf("Unicode character_length: %v", got)
	}
	// type(null) -> null
	res = run(t, g, `RETURN type(null), id(null), labels(null), properties(null)`)
	for _, got := range col(res, 0) {
		if got != nil {
			t.Fatalf("type(null): %v", got)
		}
	}
	// properties on map
	res = run(t, g, `RETURN properties({x: 1})`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{map[string]any{"x": int64(1)}}) {
		t.Fatalf("properties map: %v", got)
	}
	// keys on map
	res = run(t, g, `RETURN keys({x: 1})`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{[]any{"x"}}) {
		t.Fatalf("keys map: %v", got)
	}
}

func TestHeadLastTailEmpty(t *testing.T) {
	g := fixture(t)
	for _, q := range []string{`RETURN head([])`, `RETURN last([])`, `RETURN tail([])`, `RETURN tail([1])`} {
		res := run(t, g, q)
		if res.RowCount() != 1 {
			t.Fatalf("%q rows: %d", q, res.RowCount())
		}
	}
	res := run(t, g, `RETURN head([1])`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(1)}) {
		t.Fatalf("head: %v", got)
	}
	// asList error via tail on non-list
	if err := runErr(t, g, `RETURN tail(5)`); err == nil {
		t.Fatal("expected tail non-list error")
	}
}

func TestIsEmptyVariants(t *testing.T) {
	g := fixture(t)
	for _, tc := range []struct {
		q    string
		want any
	}{
		{`RETURN isEmpty(null)`, nil},
		{`RETURN isEmpty("x")`, false},
		{`RETURN isEmpty([1])`, false},
		{`RETURN isEmpty({a:1})`, false},
	} {
		res := run(t, g, tc.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{tc.want}) {
			t.Fatalf("%q: %v want %v", tc.q, got, tc.want)
		}
	}
	for _, function := range RegisteredFunctions() {
		if function.Name == "isEmpty" {
			if function.Signature != "isEmpty(input :: STRING | MAP | LIST<ANY>) :: BOOLEAN" {
				t.Fatalf("isEmpty catalog signature = %q", function.Signature)
			}
			return
		}
	}
	t.Fatal("isEmpty is missing from the built-in function catalog")
}

func TestSignAndSubstringEdges(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `RETURN sign(0), sign(-2.5)`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(0)}) {
		t.Fatalf("sign 0: %v", got)
	}
	if got := col(res, 1); !reflect.DeepEqual(got, []any{int64(-1)}) {
		t.Fatalf("sign neg: %v", got)
	}
	res = run(t, g, `RETURN substring("hello", 10), substring("hello", -2)`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{""}) {
		t.Fatalf("substring oob: %v", got)
	}
	if got := col(res, 1); !reflect.DeepEqual(got, []any{"lo"}) {
		t.Fatalf("substring neg: %v", got)
	}
}

func TestPredCallEmptyList(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `RETURN all(x IN [] WHERE x)`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{true}) {
		t.Fatalf("all empty: %v", got)
	}
	res = run(t, g, `RETURN any(x IN [])`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{false}) {
		t.Fatalf("any empty: %v", got)
	}
	// non-list errors
	if err := runErr(t, g, `RETURN all(x IN 5 WHERE x)`); err == nil {
		t.Fatal("expected pred non-list error")
	}
}

func TestWriteErrors(t *testing.T) {
	g := fixture(t)
	if err := runErr(t, g, `MATCH (n) SET n = 5`); err == nil {
		t.Fatal("expected SET = non-map error")
	}
	if err := runErr(t, g, `MATCH (n) SET n:Label`); err != nil {
		t.Fatalf("SET label should work: %v", err)
	}
	if err := runErr(t, g, `MATCH ()-[r]->() SET r = {a:1}`); err != nil {
		t.Fatalf("SET rel props should work: %v", err)
	}
	if err := runErr(t, g, `MATCH ()-[r]->() REMOVE r.since`); err != nil {
		t.Fatalf("REMOVE rel prop should work: %v", err)
	}
}

func TestGraphMutationHelpers(t *testing.T) {
	g := graph.New()
	id, _ := g.AddNode([]string{"A"}, map[string]any{"x": int64(1)})
	_ = g.SetNodeProp(id, "y", "v")
	g.RemoveNodeProp(id, "x")
	g.AddNodeLabel(id, "B")
	g.RemoveNodeLabel(id, "A")
	if g.Node(id).Props["y"] != "v" || len(g.Node(id).Labels) != 1 {
		t.Fatalf("mutation helpers: %+v", g.Node(id))
	}
	rid, _ := g.AddRel("R", id, id, map[string]any{"p": int64(1)})
	_ = g.SetRelProp(rid, "q", int64(2))
	g.RemoveRelProp(rid, "p")
	if g.Rel(rid).Props["q"] != int64(2) {
		t.Fatalf("rel mutation: %+v", g.Rel(rid))
	}
	// errors
	if err := g.SetNodeProp(999, "x", int64(1)); err == nil {
		t.Fatal("expected missing-node error")
	}
	if err := g.SetNodeProp(id, "x", []int{1}); err == nil {
		t.Fatal("expected invalid value error")
	}
	if err := g.SetRelProp(999, "x", int64(1)); err == nil {
		t.Fatal("expected missing-rel error")
	}
	if err := g.ReplaceNodeProps(id, map[string]any{"z": []int{1}}); err == nil {
		t.Fatal("expected replace invalid error")
	}
	if err := g.DeleteNode(999, false); err == nil {
		t.Fatal("expected missing-node delete error")
	}
}
