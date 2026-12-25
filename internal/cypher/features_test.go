package cypher

import (
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestCreateAndReturn(t *testing.T) {
	g := graph.New()
	res := run(t, g, `CREATE (a:Person {name:"Alice"}) -[:KNOWS {since:2020}]-> (b:Person {name:"Bob"}) RETURN a.name, b.name`)
	if res.RowCount() != 1 {
		t.Fatalf("rows: %d", res.RowCount())
	}
	if g.NodeCount() != 2 || g.RelCount() != 1 {
		t.Fatalf("state: %d nodes %d rels", g.NodeCount(), g.RelCount())
	}
}

func TestCreateChainedAndIncoming(t *testing.T) {
	g := graph.New()
	run(t, g, `CREATE (a:A) -[:R]-> (b:B) -[:S]-> (c:C)`)
	if g.NodeCount() != 3 || g.RelCount() != 2 {
		t.Fatalf("chained: %d/%d", g.NodeCount(), g.RelCount())
	}
	g2 := graph.New()
	run(t, g2, `CREATE (a:A) <-[:R]- (b:B)`)
	r := g2.Rel(0)
	if r.Start != 1 || r.End != 0 {
		t.Fatalf("incoming endpoints: %d->%d", r.Start, r.End)
	}
}

func TestCreateReusesBoundVar(t *testing.T) {
	g := fixture(t)
	run(t, g, `MATCH (a:Person {name:"Alice"}) CREATE (a) -[:KNOWS]-> (n:New {v:1})`)
	if g.NodeCount() != 5 {
		t.Fatalf("nodes: %d", g.NodeCount())
	}
	found := false
	for _, r := range g.Rels() {
		if r.Type == "KNOWS" && g.Node(r.Start).Props["name"] == "Alice" && g.Node(r.End).Labels[0] == "New" {
			found = true
		}
	}
	if !found {
		t.Fatal("expected new rel from Alice to New")
	}
}

func TestMergeCreateAndMatch(t *testing.T) {
	g := graph.New()
	// First MERGE creates.
	run(t, g, `MERGE (n:Person {name:"Alice"}) ON CREATE SET n.created = true`)
	if g.NodeCount() != 1 {
		t.Fatalf("nodes after create-merge: %d", g.NodeCount())
	}
	if g.Node(0).Props["created"] != true {
		t.Fatalf("ON CREATE not applied: %v", g.Node(0).Props)
	}
	// Second MERGE matches, applies ON MATCH.
	run(t, g, `MERGE (n:Person {name:"Alice"}) ON MATCH SET n.seen = true`)
	if g.NodeCount() != 1 {
		t.Fatalf("merge must not duplicate: %d", g.NodeCount())
	}
	if g.Node(0).Props["seen"] != true {
		t.Fatalf("ON MATCH not applied: %v", g.Node(0).Props)
	}
}

func TestSetClauses(t *testing.T) {
	g := fixture(t)
	run(t, g, `MATCH (n {name:"Bob"}) SET n.age = 26, n:Extra`)
	if g.Node(1).Props["age"] != int64(26) {
		t.Fatalf("set prop: %v", g.Node(1).Props)
	}
	if !reflect.DeepEqual(g.Node(1).Labels, []string{"Person", "Extra"}) {
		t.Fatalf("set label: %v", g.Node(1).Labels)
	}
	// SET n = {props} replaces properties.
	run(t, g, `MATCH (n {name:"Bob"}) SET n = {name:"Bob", x:1}`)
	if _, ok := g.Node(1).Props["age"]; ok {
		t.Fatalf("SET = must replace props: %v", g.Node(1).Props)
	}
	if g.Node(1).Props["x"] != int64(1) {
		t.Fatalf("SET = props: %v", g.Node(1).Props)
	}
}

func TestRemoveClauses(t *testing.T) {
	g := fixture(t)
	run(t, g, `MATCH (n {name:"Alice"}) REMOVE n.age`)
	if _, ok := g.Node(0).Props["age"]; ok {
		t.Fatal("REMOVE prop failed")
	}
	run(t, g, `MATCH (n {name:"Alice"}) REMOVE n:Engineer`)
	if reflect.DeepEqual(g.Node(0).Labels, []string{"Person", "Engineer"}) {
		t.Fatalf("REMOVE label failed: %v", g.Node(0).Labels)
	}
}

func TestDeleteAndDetach(t *testing.T) {
	g := graph.New()
	run(t, g, `CREATE (a:A) -[:R]-> (b:B)`)
	// Non-detach delete of a node with a rel must error.
	if err := runErr(t, g, `MATCH (a:A) DELETE a`); err == nil {
		t.Fatal("expected error deleting node with rels without DETACH")
	}
	// DETACH DELETE removes the node and its rels.
	run(t, g, `MATCH (a:A) DETACH DELETE a`)
	if g.NodeCount() != 1 || g.RelCount() != 0 {
		t.Fatalf("after detach: %d nodes %d rels", g.NodeCount(), g.RelCount())
	}
	// Delete a relationship directly.
	g2 := graph.New()
	run(t, g2, `CREATE (a:A)-[:R]->(b:B)`)
	run(t, g2, `MATCH ()-[r:R]->() DELETE r`)
	if g2.RelCount() != 0 {
		t.Fatal("delete rel failed")
	}
}

func TestUnwind(t *testing.T) {
	g := graph.New()
	res := run(t, g, `UNWIND [1,2,3] AS x RETURN x`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(1), int64(2), int64(3)}) {
		t.Fatalf("unwind: %v", got)
	}
	// UNWIND with a previous match.
	g = fixture(t)
	res = run(t, g, `MATCH (n {name:"Alice"}) UNWIND [1,2] AS x RETURN n.name, x`)
	if res.RowCount() != 2 {
		t.Fatalf("unwind with match: %d rows", res.RowCount())
	}
}

func TestForeach(t *testing.T) {
	g := graph.New()
	run(t, g, `CREATE (root:R) FOREACH (x IN range(1,3) | CREATE (root)-[:CHILD]->(c:Child {n:x}))`)
	if g.NodeCount() != 4 || g.RelCount() != 3 {
		t.Fatalf("foreach: %d nodes %d rels", g.NodeCount(), g.RelCount())
	}
}

func TestWithClause(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `MATCH (n:Person) WITH n WHERE n.age > 26 RETURN n.name ORDER BY n.name`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"Alice", "Carol", "Dave"}) {
		t.Fatalf("with: %v", got)
	}
	// WITH aggregation into the next stage.
	res = run(t, g, `MATCH (n) WITH n.age AS age RETURN sum(age)`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(120)}) {
		t.Fatalf("with agg: %v", got)
	}
}

func TestOptionalMatch(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `MATCH (a:Person) OPTIONAL MATCH (a)-[:LIKES]->(b) RETURN a.name, b.name AS liked ORDER BY a.name`)
	// Only Bob has a LIKES. Others get null for b.
	if res.RowCount() != 4 {
		t.Fatalf("optional: %d rows", res.RowCount())
	}
	var hasNull bool
	for _, r := range res.Rows {
		if r[1] == nil {
			hasNull = true
		}
	}
	if !hasNull {
		t.Fatal("optional match should produce null for unmatched")
	}
}

func TestUnion(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `MATCH (n) WHERE n.age > 29 RETURN n.name UNION MATCH (n) WHERE n.age < 26 RETURN n.name`)
	// UNION deduplicates; order is not guaranteed.
	got := map[any]bool{}
	for _, v := range col(res, 0) {
		got[v] = true
	}
	if len(got) != 4 || !got["Alice"] || !got["Bob"] || !got["Carol"] || !got["Dave"] {
		t.Fatalf("union set: %v", got)
	}
	res = run(t, g, `MATCH (n) RETURN n.age UNION ALL MATCH (n) RETURN n.age`)
	if res.RowCount() != 8 {
		t.Fatalf("union all: %d rows", res.RowCount())
	}
	// UNION dedups: 4 distinct ages across both sides.
	res = run(t, g, `MATCH (n) RETURN n.age UNION MATCH (n) RETURN n.age`)
	if res.RowCount() != 3 {
		t.Fatalf("union dedup: %d rows", res.RowCount())
	}
}

func TestWriteAtomicAcrossClauses(t *testing.T) {
	g := fixture(t)
	before := g.NodeCount()
	// A query that creates then fails must leave the graph unchanged.
	if err := runErr(t, g, `CREATE (a:P {x:1}) WITH a CREATE (b:Q {bad: []int{1}})`); err == nil {
		t.Fatal("expected error")
	}
	if g.NodeCount() != before {
		t.Fatal("failed multi-clause write must not mutate")
	}
}

func TestCreateValidationErrors(t *testing.T) {
	g := graph.New()
	_, _ = g.AddNode([]string{"A"}, nil)
	_, _ = g.AddNode([]string{"B"}, nil)
	_, _ = g.AddRel("R", 0, 1, nil)
	cases := []string{
		`CREATE (a)-[r]-(b)`,                                  // no direction
		`CREATE (a)-[:X|:Y]->(b)`,                             // multiple types
		`CREATE (a)-[:X*]->(b)`,                               // variable-length
		`MATCH (n:A) CREATE (n:B)`,                            // bound node with label
		`MATCH (n:A) CREATE (n {x:1})`,                        // bound node with props
		`MATCH ()-[r]->() CREATE (a)-[:X]->(b), (c)-[r]->(d)`, // re-bind rel
	}
	for _, src := range cases {
		if err := runErr(t, g, src); err == nil {
			t.Fatalf("expected error for %q", src)
		}
	}
	// Valid: reuse bound node without labels/props, create new rel.
	g2 := graph.New()
	_, _ = g2.AddNode([]string{"A"}, nil)
	run(t, g2, `MATCH (a:A) CREATE (a)-[:X]->(n:New {v:1})`)
	if g2.NodeCount() != 2 {
		t.Fatalf("valid create: %d nodes", g2.NodeCount())
	}
}
