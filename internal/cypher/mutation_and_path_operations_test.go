package cypher

import (
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestHasCreateAPI(t *testing.T) {
	q, _ := Parse(`CREATE (n:P)`)
	if !HasCreate(q) {
		t.Fatal("HasCreate should be true")
	}
	q, _ = Parse(`MATCH (n) RETURN n`)
	if HasCreate(q) {
		t.Fatal("HasCreate should be false")
	}
}

func TestDeleteListAndPath(t *testing.T) {
	g := graph.New()
	_, _ = g.AddNode([]string{"A"}, nil)
	_, _ = g.AddNode([]string{"B"}, nil)
	_, _ = g.AddNode([]string{"C"}, nil)
	_, _ = g.AddRel("R1", 0, 1, nil)
	_, _ = g.AddRel("R2", 1, 2, nil)
	// DELETE a list of rels.
	run(t, g, `MATCH ()-[r]->() WITH collect(r) AS rs FOREACH (r IN rs | DELETE r)`)
	if g.RelCount() != 0 {
		t.Fatalf("delete list: %d rels", g.RelCount())
	}
	// DELETE a path (detaches rels then nodes).
	g2 := graph.New()
	_, _ = g2.AddNode([]string{"A"}, nil)
	_, _ = g2.AddNode([]string{"B"}, nil)
	_, _ = g2.AddRel("R", 0, 1, nil)
	run(t, g2, `MATCH p = (a:A)-[r:R]->(b:B) DELETE p`)
	if g2.NodeCount() != 0 || g2.RelCount() != 0 {
		t.Fatalf("delete path: %d nodes %d rels", g2.NodeCount(), g2.RelCount())
	}
}

func TestRenderPath(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `MATCH p = (a {name:"Bob"})-[:LIKES]->(b) RETURN p`)
	cell := res.Rows[0][0]
	if _, ok := cell.([]any); !ok {
		t.Fatalf("path render: %T", cell)
	}
	// ORDER BY relationship (renderScalar rel branch).
	res = run(t, g, `MATCH (a)-[r]->(b) RETURN a.name ORDER BY r`)
	if res.RowCount() != 4 {
		t.Fatalf("order by rel: %d", res.RowCount())
	}
}

func TestSumFloatAndEvalBoundErrors(t *testing.T) {
	g := fixture(t)
	if err := runErr(t, g, `RETURN sum([1.5, 2.5])`); err == nil {
		t.Fatal("sum over a list should be rejected")
	}
	if err := runErr(t, g, `MATCH (n) RETURN n LIMIT "x"`); err == nil {
		t.Fatal("expected non-integer limit error")
	}
}

func TestDescribeBranches(t *testing.T) {
	g := fixture(t)
	cases := []string{
		`RETURN toUpper([1])`,   // describe(list)
		`RETURN toUpper({a:1})`, // describe(map)
		`RETURN toUpper(5)`,     // describe(int)
		`RETURN toUpper(true)`,  // describe(bool)
	}
	for _, src := range cases {
		if err := runErr(t, g, src); err == nil {
			t.Fatalf("expected error for %q", src)
		}
	}
}

func TestIndexMapBranches(t *testing.T) {
	g := fixture(t)
	// map index with non-string key -> error (Neo4j/TCK InvalidArgumentType).
	if err := runErr(t, g, `RETURN {a:1}[1]`); err == nil {
		t.Fatalf("map non-string index should error")
	}
	// list index with non-int key -> error.
	if err := runErr(t, g, `RETURN [1,2]["a"]`); err == nil {
		t.Fatalf("list string index should error")
	}
	// valid map and list indexing still work.
	res := run(t, g, `RETURN {a:1}["a"], [1,2][0]`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(1)}) {
		t.Fatalf("map index: %v", got)
	}
	if got := col(res, 1); !reflect.DeepEqual(got, []any{int64(1)}) {
		t.Fatalf("list index: %v", got)
	}
}

func TestLogicalNullFalsePaths(t *testing.T) {
	g := fixture(t)
	// AND: null AND false -> false; OR: null OR true -> true; OR: null OR false -> null.
	res := run(t, g, `RETURN null AND false`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{false}) {
		t.Fatalf("null AND false: %v", got)
	}
	res = run(t, g, `RETURN null OR true`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{true}) {
		t.Fatalf("null OR true: %v", got)
	}
	res = run(t, g, `RETURN null OR false`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{nil}) {
		t.Fatalf("null OR false: %v", got)
	}
	res = run(t, g, `RETURN null AND true`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{nil}) {
		t.Fatalf("null AND true: %v", got)
	}
}

func TestMergeSetPropsOnRel(t *testing.T) {
	g := fixture(t)
	// SET property on a relationship.
	run(t, g, `MATCH ()-[r:KNOWS {since:2018}]->() SET r.since = 2000`)
	if g.Rel(1).Props["since"] != int64(2000) {
		t.Fatalf("set rel prop: %v", g.Rel(1).Props)
	}
	// MERGE a relationship pattern.
	g2 := graph.New()
	run(t, g2, `CREATE (a:A)-[:R]->(b:B)`)
	run(t, g2, `MERGE (a:A)-[r:R]->(b:B)`)
	if g2.RelCount() != 1 {
		t.Fatalf("merge rel must not duplicate: %d", g2.RelCount())
	}
}
