package cypher

import (
	"testing"

	"github.com/gzigurella/GrafQLite/internal/graph"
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
		`MATCH p = (n)-->(m) RETURN length(p)`,
		`MATCH (n) WITH n MATCH (n)-->(m) RETURN m`,
	}
	for _, q := range cases {
		if err := runErr(t, g, q); err != nil {
			t.Fatalf("unexpected error for valid %q: %v", q, err)
		}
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
