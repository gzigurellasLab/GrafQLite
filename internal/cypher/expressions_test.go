package cypher

import (
	"reflect"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestListAndIndexing(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `RETURN [1,2,3][1]`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(2)}) {
		t.Fatalf("index: %v", got)
	}
	// negative index
	res = run(t, g, `RETURN [1,2,3][-1]`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(3)}) {
		t.Fatalf("neg index: %v", got)
	}
	// out of range
	res = run(t, g, `RETURN [1,2,3][5]`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{nil}) {
		t.Fatalf("oob: %v", got)
	}
	// slice
	res = run(t, g, `RETURN [1,2,3,4][1..3]`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{[]any{int64(2), int64(3)}}) {
		t.Fatalf("slice: %v", got)
	}
	// map index and prop access on map
	res = run(t, g, `RETURN {a: 1, b: 2}["a"], {a: 1}.a`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(1)}) {
		t.Fatalf("map index: %v", got)
	}
	if got := col(res, 1); !reflect.DeepEqual(got, []any{int64(1)}) {
		t.Fatalf("map prop: %v", got)
	}
}

func TestListAndMapLiteral(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `RETURN [1, "two", true] AS l`)
	if res.Rows[0][0].([]any) == nil {
		t.Fatal("list literal failed")
	}
	res = run(t, g, `MATCH (n {name:"Alice"}) RETURN {name: n.name, age: n.age} AS m`)
	m := res.Rows[0][0].(map[string]any)
	if m["name"] != "Alice" || m["age"] != int64(30) {
		t.Fatalf("map literal: %v", m)
	}
	if err := runErr(t, g, `RETURN {a: 1} + {b: 2}`); err == nil {
		t.Fatal("map addition should remain unsupported, matching Neo4j")
	}
}

func TestGQLConcatenationOperatorRequiresLikeOperands(t *testing.T) {
	g := graph.New()
	for _, tc := range []struct {
		query string
		want  any
	}{
		{query: `RETURN "Alpha" || " " || "Beta"`, want: "Alpha Beta"},
		{query: `RETURN [1, 2] || [3, 4]`, want: []any{int64(1), int64(2), int64(3), int64(4)}},
		{query: `RETURN [1, null] || [2.0]`, want: []any{int64(1), nil, float64(2)}},
		{query: `RETURN ['x'] || []`, want: []any{"x"}},
		{query: `RETURN "left" || "right"`, want: "leftright"},
		{query: `RETURN "x" || null`, want: nil},
		{query: `RETURN null || [1]`, want: nil},
	} {
		result, err := Exec(g, mustParse(t, tc.query))
		if err != nil || result.RowCount() != 1 || !reflect.DeepEqual(result.Rows[0][0], tc.want) {
			t.Errorf("%s = %#v, err=%v; want %#v", tc.query, result, err, tc.want)
		}
	}
	for _, tc := range []struct {
		query string
		want  string
	}{
		{query: `RETURN 1 + "text"`, want: "1text"},
		{query: `RETURN "text" + 1`, want: "text1"},
		{query: `RETURN true + "!"`, want: "true!"},
		{query: `RETURN "value=" + false`, want: "value=false"},
	} {
		result, err := Exec(g, mustParse(t, tc.query))
		if err != nil || result.RowCount() != 1 || result.Rows[0][0] != tc.want {
			t.Errorf("Cypher string addition %s = %#v, err=%v; want %q", tc.query, result, err, tc.want)
		}
	}
	for _, query := range []string{
		`RETURN [1] || 2`,
		`RETURN 1 || [2]`,
		`RETURN 1 || 2`,
		`RETURN "text" || [1]`,
	} {
		if _, err := Exec(g, mustParse(t, query)); err == nil || !strings.Contains(err.Error(), "Type mismatch") {
			t.Errorf("%s error = %v; want operand-type error", query, err)
		}
	}
	if _, err := ExecParams(g, mustParse(t, `RETURN $value || [2]`), Params{"value": int64(1)}); err == nil || !strings.Contains(err.Error(), "Type mismatch for parameter 'value': expected String or List<T> but was Integer") {
		t.Errorf("parameterized GQL concatenation error = %v; want operand-type error", err)
	}
	for _, tc := range []struct {
		query string
		want  []any
	}{
		{query: `RETURN [1] + 2`, want: []any{int64(1), int64(2)}},
		{query: `RETURN 1 + [2]`, want: []any{int64(1), int64(2)}},
	} {
		result, err := Exec(g, mustParse(t, tc.query))
		if err != nil || !reflect.DeepEqual(result.Rows[0][0], tc.want) {
			t.Errorf("legacy list addition %s = %#v, err=%v", tc.query, result, err)
		}
	}
}

func TestListComprehension(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `RETURN [x IN range(1,5) WHERE x % 2 = 0 | x * 10]`)
	want := []any{int64(20), int64(40)}
	if got := col(res, 0); !reflect.DeepEqual(got, []any{want}) {
		t.Fatalf("list comp: %v", got)
	}
	// without WHERE/result
	res = run(t, g, `RETURN [x IN [1,2,3]]`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{[]any{int64(1), int64(2), int64(3)}}) {
		t.Fatalf("list comp no-filter: %v", got)
	}
}

func TestPatternComprehension(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `MATCH (a {name:"Alice"}) RETURN [(a)-[:KNOWS]->(b) | b.name] AS knows ORDER BY a.name`)
	got := res.Rows[0][0].([]any)
	if len(got) != 2 {
		t.Fatalf("pattern comp: %v", got)
	}
	set := map[any]bool{}
	for _, n := range got {
		set[n] = true
	}
	if !set["Bob"] || !set["Carol"] {
		t.Fatalf("pattern comp set: %v", set)
	}
}

func TestCaseExpression(t *testing.T) {
	g := fixture(t)
	// searched CASE
	res := run(t, g, `MATCH (n) RETURN CASE WHEN n.age > 30 THEN "old" WHEN n.age > 26 THEN "mid" ELSE "young" END AS band ORDER BY band, n.name`)
	if res.RowCount() != 4 {
		t.Fatalf("case rows: %d", res.RowCount())
	}
	// simple CASE
	res = run(t, g, `RETURN CASE 2 WHEN 1 THEN "one" WHEN 2 THEN "two" ELSE "other" END`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"two"}) {
		t.Fatalf("simple case: %v", got)
	}
}

func TestPredicates(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `MATCH (n) WHERE n.name IN ["Alice", "Dave"] RETURN n.name ORDER BY n.name`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"Alice", "Dave"}) {
		t.Fatalf("IN: %v", got)
	}
	res = run(t, g, `MATCH (n) WHERE n.name STARTS WITH "A" RETURN n.name`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"Alice"}) {
		t.Fatalf("STARTS WITH: %v", got)
	}
	res = run(t, g, `MATCH (n) WHERE n.name ENDS WITH "e" RETURN n.name ORDER BY n.name`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"Alice", "Dave"}) {
		t.Fatalf("ENDS WITH: %v", got)
	}
	res = run(t, g, `MATCH (n) WHERE n.name CONTAINS "ar" RETURN n.name`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"Carol"}) {
		t.Fatalf("CONTAINS: %v", got)
	}
	res = run(t, g, `MATCH (n) WHERE n.name =~ "A.*" RETURN n.name`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"Alice"}) {
		t.Fatalf("=~: %v", got)
	}
}

func TestPredicateFunctions(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `RETURN all(x IN [2,4,6] WHERE x % 2 = 0)`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{true}) {
		t.Fatalf("all: %v", got)
	}
	res = run(t, g, `RETURN any(x IN [1,3,4] WHERE x % 2 = 0)`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{true}) {
		t.Fatalf("any: %v", got)
	}
	res = run(t, g, `RETURN none(x IN [1,3] WHERE x % 2 = 0)`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{true}) {
		t.Fatalf("none: %v", got)
	}
	res = run(t, g, `RETURN single(x IN [1,2,3] WHERE x % 2 = 0)`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{true}) {
		t.Fatalf("single: %v", got)
	}
}

func TestVariableLengthPath(t *testing.T) {
	// 0-1-2-3 chain
	g := graph.New()
	for i := 0; i < 4; i++ {
		g.AddNode([]string{"N"}, graph.Properties{"i": int64(i)})
	}
	for i := 0; i < 3; i++ {
		g.AddRel("NEXT", uint64(i), uint64(i+1), nil)
	}
	// from 0, length 2 paths reach 2.
	res := run(t, g, `MATCH (a {i:0}) -[:NEXT*2]-> (b) RETURN b.i`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(2)}) {
		t.Fatalf("var-length *2: %v", got)
	}
	// 0..2 range
	res = run(t, g, `MATCH (a {i:0}) -[:NEXT*1..2]-> (b) RETURN b.i ORDER BY b.i`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(1), int64(2)}) {
		t.Fatalf("var-length *1..2: %v", got)
	}
	// unbounded reaches 3
	res = run(t, g, `MATCH (a {i:0}) -[:NEXT*]-> (b) RETURN b.i ORDER BY b.i`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(1), int64(2), int64(3)}) {
		t.Fatalf("var-length *: %v", got)
	}
}

func TestMultipleRelTypes(t *testing.T) {
	g := graph.New()
	g.AddNode([]string{"A"}, nil)
	g.AddNode([]string{"B"}, nil)
	g.AddRel("KNOWS", 0, 1, nil)
	g.AddRel("LIKES", 0, 1, nil)
	res := run(t, g, `MATCH (a)-[:KNOWS|:LIKES]->(b) RETURN count(*)`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(2)}) {
		t.Fatalf("multi-type: %v", got)
	}
}

func TestPathAssignment(t *testing.T) {
	g := fixture(t)
	// Alice has two KNOWS paths; each is length 1.
	res := run(t, g, `MATCH p = (a {name:"Alice"})-[:KNOWS]->(b) RETURN length(p)`)
	if res.RowCount() != 2 {
		t.Fatalf("path count: %d", res.RowCount())
	}
	for _, v := range col(res, 0) {
		if v != int64(1) {
			t.Fatalf("path length: %v", col(res, 0))
		}
	}
	// nodes(p)[1] is the target; names are Bob or Carol.
	res = run(t, g, `MATCH p = (a {name:"Alice"})-[:KNOWS]->(b) RETURN nodes(p)[1].name AS n`)
	names := map[any]bool{}
	for _, v := range col(res, 0) {
		names[v] = true
	}
	if !names["Bob"] || !names["Carol"] {
		t.Fatalf("nodes(p): %v", names)
	}
	res = run(t, g, `MATCH p = (a {name:"Alice"})-[:KNOWS]->(b) RETURN size(relationships(p))`)
	if res.RowCount() != 2 {
		t.Fatalf("relationships(p) rows: %d", res.RowCount())
	}
}

func TestParameters(t *testing.T) {
	g := fixture(t)
	res := runP(t, g, `MATCH (n {name: $name}) RETURN n.age`, Params{"name": "Alice"})
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(30)}) {
		t.Fatalf("param match: %v", got)
	}
	res = runP(t, g, `MATCH (n) WHERE n.age >= $min RETURN n.name ORDER BY n.name`, Params{"min": int64(30)})
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"Alice", "Carol", "Dave"}) {
		t.Fatalf("param where: %v", got)
	}
	res = runP(t, g, `MATCH (n) RETURN n.name LIMIT $n`, Params{"n": int64(2)})
	if res.RowCount() != 2 {
		t.Fatalf("param limit: %d", res.RowCount())
	}
	if err := runErrP(t, g, `RETURN $missing`, Params{}); err == nil {
		t.Fatal("expected missing parameter error")
	}
}

func TestLogicalXor(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `RETURN true XOR false`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{true}) {
		t.Fatalf("xor: %v", got)
	}
	res = run(t, g, `RETURN true XOR true`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{false}) {
		t.Fatalf("xor2: %v", got)
	}
}

func runErrP(t *testing.T, g *graph.Graph, src string, p Params) error {
	t.Helper()
	q, err := Parse(src)
	if err != nil {
		return err
	}
	_, err = ExecParams(g, q, p)
	return err
}

func TestPatternPredicates(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `MATCH (n) WHERE (n)-[:KNOWS]->() RETURN n.name ORDER BY n.name`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"Alice", "Dave"}) {
		t.Fatalf("outgoing pattern pred: %v", got)
	}
	// undirected pattern predicate
	res = run(t, g, `MATCH (n) WHERE (n)--() RETURN count(n)`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(4)}) {
		t.Fatalf("undirected pred: %v", got)
	}
	// pattern predicate that matches nothing
	res = run(t, g, `MATCH (n) WHERE (n)-[:LIKES]->() RETURN n.name`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"Bob"}) {
		t.Fatalf("likes pred: %v", got)
	}
}
