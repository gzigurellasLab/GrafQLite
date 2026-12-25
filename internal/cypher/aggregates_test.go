package cypher

import (
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestCountVariants(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `MATCH (n) RETURN count(*)`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(4)}) {
		t.Fatalf("count(*): %v", got)
	}
	res = run(t, g, `MATCH (n) WHERE n.age > 26 RETURN count(n)`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(3)}) {
		t.Fatalf("count(n): %v", got)
	}
	res = run(t, g, `MATCH (n) RETURN count(DISTINCT n.age)`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(3)}) {
		t.Fatalf("count distinct: %v", got)
	}
	// count over no rows yields 0 (single row).
	res = run(t, g, `MATCH (n) WHERE n.age > 1000 RETURN count(n)`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(0)}) {
		t.Fatalf("count empty: %v", got)
	}
}

func TestCountRelationshipAfterWhereProducesZeroForNoMatches(t *testing.T) {
	g := graph.New()
	from, _ := g.AddNode(nil, nil)
	to, _ := g.AddNode(nil, nil)
	if _, err := g.AddRel("REL", from, to, graph.Properties{"code": int64(1)}); err != nil {
		t.Fatal(err)
	}
	unaggregated := run(t, g, `MATCH ()-[r:REL]->() WHERE r.code = 2 RETURN r.code`)
	if len(unaggregated.Rows) != 0 {
		t.Fatalf("relationship WHERE returned rows for a nonmatching value: %#v", unaggregated.Rows)
	}
	res := run(t, g, `MATCH ()-[r:REL]->() WHERE r.code = 2 RETURN count(r)`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(0)}) {
		t.Fatalf("count after relationship WHERE with no matches = %#v, want [0]", got)
	}
	secured, err := ExecParams(g, mustParse(t, `MATCH ()-[r:REL]->() RETURN count(*)`), Params{
		EntityAccessFilterParam: EntityAccessFilter(func(kind string, _ any, _ *graph.Graph) (bool, error) {
			return kind != "RELATIONSHIP", nil
		}),
	})
	if err != nil || !reflect.DeepEqual(col(secured, 0), []any{int64(0)}) {
		t.Fatalf("count bypassed relationship visibility filtering: result=%#v err=%v", secured, err)
	}
}

func TestAggregateFunctions(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `MATCH (n) RETURN sum(n.age)`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(120)}) {
		t.Fatalf("sum: %v", got)
	}
	res = run(t, g, `MATCH (n) RETURN avg(n.age)`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{float64(30)}) {
		t.Fatalf("avg: %v", got)
	}
	res = run(t, g, `MATCH (n) RETURN min(n.age), max(n.age)`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(25)}) {
		t.Fatalf("min: %v", got)
	}
	if got := col(res, 1); !reflect.DeepEqual(got, []any{int64(35)}) {
		t.Fatalf("max: %v", got)
	}
	res = run(t, g, `MATCH (n) RETURN collect(n.name)`)
	c := res.Rows[0][0].([]any)
	if len(c) != 4 {
		t.Fatalf("collect: %v", c)
	}
	res = run(t, g, `MATCH (n) RETURN sum(DISTINCT n.age)`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(90)}) {
		t.Fatalf("sum distinct: %v", got)
	}
}

func TestAggregateGroupBy(t *testing.T) {
	g := fixture(t)
	// Group by Engineer vs not.
	res := run(t, g, `MATCH (n) RETURN n:Engineer AS isEng, count(*) ORDER BY isEng`)
	// Two groups: engineers (Alice, Carol) = 2, others (Bob, Dave) = 2.
	rows := map[bool]int64{}
	for _, r := range res.Rows {
		rows[r[0].(bool)] = r[1].(int64)
	}
	if rows[true] != 2 || rows[false] != 2 {
		t.Fatalf("group by: %v", rows)
	}
}

func TestStringFunctions(t *testing.T) {
	g := fixture(t)
	cases := []struct {
		q    string
		want any
	}{
		{`RETURN toUpper("abc")`, "ABC"},
		{`RETURN toLower("ABC")`, "abc"},
		{`RETURN substring("hello", 1, 3)`, "ell"},
		{`RETURN substring("hello", 2)`, "llo"},
		{`RETURN trim("  hi  ")`, "hi"},
		{`RETURN split("a,b,c", ",")`, []any{"a", "b", "c"}},
		{`RETURN replace("aaa", "a", "b")`, "bbb"},
		{`RETURN size("hello")`, int64(5)},
		{`RETURN toString(42)`, "42"},
		{`RETURN left("hello", 2)`, "he"},
		{`RETURN right("hello", 2)`, "lo"},
		{`RETURN reverse("abc")`, "cba"},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{c.want}) {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
}

func TestNumericFunctions(t *testing.T) {
	g := fixture(t)
	cases := []struct {
		q    string
		want any
	}{
		{`RETURN abs(-5)`, int64(5)},
		{`RETURN ceil(1.2)`, float64(2)},
		{`RETURN floor(1.8)`, float64(1)},
		{`RETURN round(1.5)`, float64(2)},
		{`RETURN sqrt(16)`, float64(4)},
		{`RETURN sign(-3)`, int64(-1)},
		{`RETURN toInteger("42")`, int64(42)},
		{`RETURN toFloat("3.5")`, float64(3.5)},
		{`RETURN toBoolean("true")`, true},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{c.want}) {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
}

func TestListFunctions(t *testing.T) {
	g := fixture(t)
	cases := []struct {
		q    string
		want any
	}{
		{`RETURN size([1,2,3])`, int64(3)},
		{`RETURN head([1,2,3])`, int64(1)},
		{`RETURN last([1,2,3])`, int64(3)},
		{`RETURN tail([1,2,3])`, []any{int64(2), int64(3)}},
		{`RETURN range(1, 5)`, []any{int64(1), int64(2), int64(3), int64(4), int64(5)}},
		{`RETURN range(5, 1, -2)`, []any{int64(5), int64(3), int64(1)}},
		{`RETURN coalesce(null, null, 3)`, int64(3)},
		{`RETURN coalesce(1, null)`, int64(1)},
		{`RETURN isEmpty([])`, true},
		{`RETURN isEmpty("")`, true},
		{`RETURN reverse([1,2,3])`, []any{int64(3), int64(2), int64(1)}},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{c.want}) {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
}

func TestKeysPropertiesFunctions(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `MATCH (n {name:"Alice"}) RETURN keys(n), properties(n)`)
	keys := res.Rows[0][0].([]any)
	set := map[any]bool{}
	for _, k := range keys {
		set[k] = true
	}
	if !set["name"] || !set["age"] || len(set) != 2 {
		t.Fatalf("keys: %v", set)
	}
	props := res.Rows[0][1].(map[string]any)
	if props["age"] != int64(30) {
		t.Fatalf("properties: %v", props)
	}
}

func TestNullFunctionSemantics(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `RETURN toUpper(null)`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{nil}) {
		t.Fatalf("null fn: %v", got)
	}
	res = run(t, g, `RETURN coalesce(null, null)`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{nil}) {
		t.Fatalf("coalesce null: %v", got)
	}
	res = run(t, g, `RETURN [1,2][10]`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{nil}) {
		t.Fatalf("oob: %v", got)
	}
}

func TestAggregateOnlyInProjection(t *testing.T) {
	g := fixture(t)
	if err := runErr(t, g, `MATCH (n) WHERE count(n) > 1 RETURN n`); err == nil {
		t.Fatal("expected error: aggregate in WHERE")
	}
	// count(*) + 1 is a valid expression with a nested aggregate.
	res := run(t, g, `RETURN count(*) + 1`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(2)}) {
		t.Fatalf("count(*)+1: %v", got)
	}
	// Neo4j rejects list-valued aggregate arguments.
	if err := runErr(t, g, `RETURN sum([1,2])`); err == nil {
		t.Fatal("sum over a list should be rejected")
	}
}

func TestArithmeticNullAndDivision(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `RETURN null + 1`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{nil}) {
		t.Fatalf("null arith: %v", got)
	}
	if err := runErr(t, g, `RETURN 1 / 0`); err == nil {
		t.Fatal("expected division by zero error")
	}
	if err := runErr(t, g, `RETURN 5 % 0`); err == nil {
		t.Fatal("expected modulo by zero error")
	}
	res = run(t, g, `RETURN 7 % 3`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(1)}) {
		t.Fatalf("modulo: %v", got)
	}
	res = run(t, g, `RETURN [1,2] + [3]`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{[]any{int64(1), int64(2), int64(3)}}) {
		t.Fatalf("list concat: %v", got)
	}
}

func TestNestedAggregates(t *testing.T) {
	g := fixture(t)
	// Aggregate inside a map literal.
	res := run(t, g, `MATCH (n:Person) RETURN {count: count(n), names: collect(n.name)} AS m`)
	m := res.Rows[0][0].(map[string]any)
	if m["count"] != int64(4) {
		t.Fatalf("nested count: %v", m)
	}
	// Aggregate inside a list literal.
	res = run(t, g, `MATCH (n:Person) RETURN [count(n), sum(n.age)] AS l`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{[]any{int64(4), int64(120)}}) {
		t.Fatalf("nested list agg: %v", got)
	}
	// Nested aggregate with GROUP BY.
	res = run(t, g, `MATCH (n) RETURN n:Engineer AS eng, {c: count(*)} AS m ORDER BY eng`)
	if res.RowCount() != 2 {
		t.Fatalf("nested group: %v", res.Rows)
	}
}

func TestNestedAggregateWithGroupKeys(t *testing.T) {
	g := fixture(t)
	// Nested aggregate referencing group-key variables in the same expression.
	res := run(t, g, `MATCH (a:Person) WITH a, count(*) AS c RETURN a.name, c ORDER BY a.name`)
	if res.RowCount() != 4 {
		t.Fatalf("group-key rows: %v", res.Rows)
	}
	// Nested aggregate inside list concat with group keys (TCK Match4 pattern).
	g2 := graph.New()
	_, _ = g2.AddNode([]string{"P"}, map[string]any{"var": "start"})
	_, _ = g2.AddNode([]string{"P"}, map[string]any{"var": "end"})
	_, _ = g2.AddNode([]string{"P"}, map[string]any{"var": int64(1)})
	res = run(t, g2, `MATCH (a:P) WITH a, [a] + collect(a) + [a] AS nodeList UNWIND nodeList AS x RETURN size(nodeList) AS n LIMIT 1`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(3)}) {
		t.Fatalf("nested list: %v", got)
	}
}

func TestNestedAggregateExprPositions(t *testing.T) {
	g := fixture(t)
	// Aggregate in CASE and in list-comprehension positions.
	res := run(t, g, `MATCH (n:Person) RETURN CASE WHEN count(*) > 0 THEN sum(n.age) ELSE 0 END`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(120)}) {
		t.Fatalf("case agg: %v", got)
	}
	// Aggregates are not allowed inside list comprehensions (Neo4j
	// InvalidAggregation).
	if err := runErr(t, g, `MATCH (n:Person) RETURN [x IN [1,2] | x * count(*)]`); err == nil {
		t.Fatal("expected error for aggregate in list comprehension")
	}
}

func TestDescribeAndSortKeyBranches(t *testing.T) {
	g := fixture(t)
	// describe(bool) / describe(float) via toUpper error messages.
	if err := runErr(t, g, `RETURN toUpper(1.5)`); err == nil {
		t.Fatal("expected error")
	}
	// DISTINCT over relationships and maps (sortKeysString rel/map branches).
	res := run(t, g, `MATCH ()-[r]->() RETURN DISTINCT r`)
	if res.RowCount() != 4 {
		t.Fatalf("distinct rels: %d", res.RowCount())
	}
	res = run(t, g, `RETURN DISTINCT {a: 1}`)
	if res.RowCount() != 1 {
		t.Fatalf("distinct map: %d", res.RowCount())
	}
}
