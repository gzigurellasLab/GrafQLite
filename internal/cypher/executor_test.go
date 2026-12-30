package cypher

import (
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// fixture builds a small social graph:
//
//	Alice(30, Engineer) -KNOWS{since:2020}-> Bob(25)
//	Alice -KNOWS{since:2018}-> Carol(35, Engineer)
//	Bob -LIKES-> Carol
//	Dave(30) -KNOWS-> Alice
func fixture(t *testing.T) *graph.Graph {
	t.Helper()
	g := graph.New()
	mk := func(labels []string, props graph.Properties) {
		t.Helper()
		if _, err := g.AddNode(labels, props); err != nil {
			t.Fatal(err)
		}
	}
	mk([]string{"Person", "Engineer"}, graph.Properties{"name": "Alice", "age": int64(30)})
	mk([]string{"Person"}, graph.Properties{"name": "Bob", "age": int64(25)})
	mk([]string{"Person", "Engineer"}, graph.Properties{"name": "Carol", "age": int64(35)})
	mk([]string{"Person"}, graph.Properties{"name": "Dave", "age": int64(30)})
	link := func(typ string, s, e uint64, props graph.Properties) {
		t.Helper()
		if _, err := g.AddRel(typ, s, e, props); err != nil {
			t.Fatal(err)
		}
	}
	link("KNOWS", 0, 1, graph.Properties{"since": int64(2020)})
	link("KNOWS", 0, 2, graph.Properties{"since": int64(2018)})
	link("LIKES", 1, 2, nil)
	link("KNOWS", 3, 0, nil)
	return g
}

func run(t *testing.T, g *graph.Graph, src string) *Result {
	t.Helper()
	return runP(t, g, src, nil)
}

func runP(t *testing.T, g *graph.Graph, src string, p Params) *Result {
	t.Helper()
	q, err := Parse(src)
	if err != nil {
		t.Fatalf("parse %q: %v", src, err)
	}
	res, err := ExecParams(g, q, p)
	if err != nil {
		t.Fatalf("exec %q: %v", src, err)
	}
	return res
}

func runErr(t *testing.T, g *graph.Graph, src string) error {
	t.Helper()
	q, err := Parse(src)
	if err != nil {
		return err
	}
	_, err = Exec(g, q)
	return err
}

func col(res *Result, i int) []any {
	out := make([]any, len(res.Rows))
	for r := range res.Rows {
		out[r] = res.Rows[r][i]
	}
	return out
}

func TestMatchAllNodes(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `MATCH (n) RETURN n.name AS name ORDER BY name`)
	if res.RowCount() != 4 {
		t.Fatalf("expected 4 rows, got %d", res.RowCount())
	}
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"Alice", "Bob", "Carol", "Dave"}) {
		t.Fatalf("names: %v", got)
	}
}

func TestMatchLabelWhere(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `MATCH (n:Engineer) WHERE n.age > 28 RETURN n.name ORDER BY n.name`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"Alice", "Carol"}) {
		t.Fatalf("got %v", got)
	}
}

func TestMatchDirections(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `MATCH (a:Person {name:"Alice"}) -[:KNOWS]-> (b) RETURN b.name ORDER BY b.name`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"Bob", "Carol"}) {
		t.Fatalf("outgoing: %v", got)
	}
	res = run(t, g, `MATCH (a:Person {name:"Alice"}) <-[:KNOWS]- (b) RETURN b.name`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"Dave"}) {
		t.Fatalf("incoming: %v", got)
	}
	res = run(t, g, `MATCH (c:Person {name:"Carol"}) -[:KNOWS]- (n) RETURN n.name`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"Alice"}) {
		t.Fatalf("undirected: %v", got)
	}
}

func TestMatchRelPropsAndTwoHop(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `MATCH (a)-[r:KNOWS {since:2018}]->(b) RETURN b.name`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"Carol"}) {
		t.Fatalf("rel props: %v", got)
	}
	res = run(t, g, `MATCH (a {name:"Alice"})-[:KNOWS]->(b)-[:LIKES]->(c) RETURN c.name`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"Carol"}) {
		t.Fatalf("two-hop: %v", got)
	}
}

func TestReturnStarAndFunctions(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `MATCH (n {name:"Bob"}) RETURN *`)
	if len(res.Columns) != 1 || res.Columns[0] != "n" || res.RowCount() != 1 {
		t.Fatalf("star: %+v cols=%v", res.Rows, res.Columns)
	}
	res = run(t, g, `MATCH (n {name:"Alice"}) RETURN id(n) AS id, labels(n) AS ls, n.age + 5 AS next`)
	if res.Rows[0][0] != int64(0) {
		t.Fatalf("id: %v", res.Rows[0][0])
	}
	if ls, ok := res.Rows[0][1].([]any); !ok || len(ls) != 2 {
		t.Fatalf("labels: %v", res.Rows[0][1])
	}
	if res.Rows[0][2] != int64(35) {
		t.Fatalf("arith: %v", res.Rows[0][2])
	}
	res = run(t, g, `MATCH (a)-[r]->(b {name:"Bob"}) RETURN type(r)`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"KNOWS"}) {
		t.Fatalf("type(): %v", got)
	}
}

func TestDistinctOrderLimitSkip(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `MATCH (n) RETURN DISTINCT n.age AS age ORDER BY age DESC SKIP 1 LIMIT 2`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(30), int64(25)}) {
		t.Fatalf("distinct/order/limit/skip: %v", got)
	}
	// Skip beyond rows.
	res = run(t, g, `MATCH (n) RETURN n SKIP 100`)
	if res.RowCount() != 0 {
		t.Fatalf("skip beyond: %d rows", res.RowCount())
	}
}

func TestNullSemantics(t *testing.T) {
	g := fixture(t)
	// n.age = null is null (falsy), not true.
	res := run(t, g, `MATCH (n) WHERE n.age = null RETURN count(n)`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(0)}) {
		t.Fatalf("=null: %v", got)
	}
	// IS NULL
	res = run(t, g, `MATCH (n) WHERE n.missing IS NULL RETURN count(n)`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(4)}) {
		t.Fatalf("IS NULL: %v", got)
	}
	res = run(t, g, `MATCH (n) WHERE n.age IS NOT NULL RETURN count(n)`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(4)}) {
		t.Fatalf("IS NOT NULL: %v", got)
	}
	// null comparison yields null in RETURN.
	res = run(t, g, `MATCH (n {name:"Bob"}) RETURN n.missing > 100`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{nil}) {
		t.Fatalf("null comparison: %v", got)
	}
}

func TestNoReturnEmptyResult(t *testing.T) {
	g := fixture(t)
	// A query without RETURN produces no rows, as in Neo4j.
	res := run(t, g, `MATCH (n) FINISH`)
	if res.RowCount() != 0 || len(res.Columns) != 0 {
		t.Fatalf("no-return: %+v", res)
	}
}

func TestWriteAtomicityOnError(t *testing.T) {
	g := fixture(t)
	before := g.NodeCount()
	if err := runErr(t, g, `CREATE (n:P {bad: []int{1}}) -[:R]-> (m:Q)`); err == nil {
		t.Fatal("expected error for invalid property type")
	}
	if g.NodeCount() != before {
		t.Fatalf("failed write must not mutate graph")
	}
}
