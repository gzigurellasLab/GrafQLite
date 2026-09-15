package cypher

import (
	"reflect"
	"testing"

	"github.com/gzigurella/GrafQLite/internal/graph"
)

func kinds(t *testing.T, q string) []OpKind {
	t.Helper()
	pq, err := Parse(q)
	if err != nil {
		t.Fatalf("parse %q: %v", q, err)
	}
	var out []OpKind
	for _, op := range BuildPlan(pq).Ops {
		out = append(out, op.Kind)
	}
	return out
}

func TestBuildPlanKinds(t *testing.T) {
	cases := map[string][]OpKind{
		`MATCH (n) RETURN n`: {OpMatch, OpReturn},
		// WHERE is folded into the preceding MATCH by the parser (no standalone WHERE op).
		`MATCH (n) WHERE n.x = 1 RETURN n`: {OpMatch, OpReturn},
		`CREATE (a:A)-[:R]->(b:B)`:         {OpCreate},
		`MERGE (m:Node) SET m.v = 1`:       {OpMerge, OpSet},
		`MATCH (n) DELETE n`:               {OpMatch, OpDelete},
		`UNWIND [1,2] AS x RETURN x`:       {OpUnwind, OpReturn},
		`FOREACH (x IN [1] | CREATE (:T))`: {OpForeach},
	}
	for src, want := range cases {
		if got := kinds(t, src); !reflect.DeepEqual(got, want) {
			t.Errorf("kinds(%q) = %v, want %v", src, got, want)
		}
	}
}

func TestBuildPlanFlagsAndQueries(t *testing.T) {
	pq := mustParseT(t, `MATCH (n:Person {name: "x"}) RETURN n`)
	plan := BuildPlan(pq)
	if plan.HasWrite() {
		t.Error("read query should not report a write op")
	}
	if !plan.HasReturn() {
		t.Error("query ending in RETURN should be terminal")
	}
	if got := plan.OpsOfKind(OpMatch); len(got) != 1 || got[0] != 0 {
		t.Errorf("OpsOfKind(MATCH) = %v, want [0]", got)
	}

	wq := mustParseT(t, `MATCH (n) SET n.v = 1`)
	if !BuildPlan(wq).HasWrite() {
		t.Error("SET query should report a write op")
	}
}

func TestBuildPlanUnion(t *testing.T) {
	pq := mustParseT(t, `MATCH (a) RETURN a.name UNION MATCH (b) RETURN b.name`)
	plan := BuildPlan(pq)
	if plan.Union == nil || plan.UnionAll {
		t.Fatalf("expected a non-ALL union sub-plan, got Union=%v UnionAll=%v", plan.Union != nil, plan.UnionAll)
	}
	if !reflect.DeepEqual(kindsOf(plan), []OpKind{OpMatch, OpReturn}) {
		t.Errorf("left branch kinds = %v", kindsOf(plan))
	}
	s := plan.String()
	if s == "" || len(s) < 3 {
		t.Fatalf("plan String too short: %q", s)
	}

	allpq := mustParseT(t, `MATCH (a) RETURN a UNION ALL MATCH (b) RETURN b`)
	ap := BuildPlan(allpq)
	if !ap.UnionAll {
		t.Error("UNION ALL should set UnionAll")
	}
}

func kindsOf(p *Plan) []OpKind {
	var out []OpKind
	for _, op := range p.Ops {
		out = append(out, op.Kind)
	}
	return out
}

// TestOptimizeClausesRoundTrip verifies the planner currently preserves clause count and kind ordering.
func TestOptimizeClausesRoundTrip(t *testing.T) {
	pq := mustParseT(t, `MATCH (n:Person {age: 30}) RETURN n`)
	before := pq.Clauses
	after := OptimizeClauses(nil, before)
	if len(after) != len(before) {
		t.Fatalf("OptimizeClauses changed clause count %d -> %d", len(before), len(after))
	}
	for i := range before {
		if kindOf(before[i]) != kindOf(after[i]) {
			t.Errorf("op %d kind changed %s -> %s", i, kindOf(before[i]), kindOf(after[i]))
		}
	}
}

func mustParseT(t *testing.T, src string) *Query {
	t.Helper()
	q, err := Parse(src)
	if err != nil {
		t.Fatalf("parse %q: %v", src, err)
	}
	return q
}

func TestJoinOrderReorderIndependentPatterns(t *testing.T) {
	g := graph.New()
	for i := 0; i < 5; i++ { // small explicit loop for a varied count
		if _, err := ExecParams(g, mustParseT(t, `CREATE (:A)`), nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ExecParams(g, mustParseT(t, `CREATE (:B {x: "rare"})`), nil); err != nil {
		t.Fatal(err)
	}

	pq := mustParseT(t, `MATCH (a:A), (b:B {x: "rare"}) RETURN a`)
	clauses := OptimizeClauses(g, pq.Clauses)
	mc, ok := clauses[0].(MatchClause)
	if !ok || len(mc.Patterns) != 2 {
		t.Fatalf("expected one MATCH with two patterns, got %#v", clauses[0])
	}
	if _, hasB := patternVars(mc.Patterns[0])["b"]; !hasB {
		t.Errorf("join-order did not move the selective B pattern first")
	}
}

func TestJoinOrderPreservesResults(t *testing.T) {
	g := graph.New()
	for i := 0; i < 4; i++ { // explicit small loop for a varied node count
		if _, err := ExecParams(g, mustParseT(t, `CREATE (:A)`), nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ExecParams(g, mustParseT(t, `CREATE (:B {x: "rare"})`), nil); err != nil {
		t.Fatal(err)
	}

	res := runP(t, g, `MATCH (a:A), (b:B {x: "rare"}) RETURN count(*) AS n`, nil)
	if res.RowCount() != 1 || res.Rows[0][0] != int64(4) { // 4 A x 1 B = 4 rows, collapsed by count
		t.Fatalf("join-order changed result set: %+v", res.Rows)
	}
}

func TestJoinOrderKeepsDependentPatterns(t *testing.T) {
	g := graph.New()
	if _, err := ExecParams(g, mustParseT(t, `CREATE (:A)`), nil); err != nil {
		t.Fatal(err)
	}
	// The two subpatterns share variable a, so they are dependent and must not be swapped even though the
	// second is more selective (no B nodes exist).
	pq := mustParseT(t, `MATCH (a:A), (b:B)-[:KNOWS]->(a) RETURN a`)
	clauses := OptimizeClauses(g, pq.Clauses)
	mc, ok := clauses[0].(MatchClause)
	if !ok || len(mc.Patterns) != 2 {
		t.Fatalf("expected two patterns, got %#v", clauses[0])
	}
	if _, keptA := patternVars(mc.Patterns[0])["a"]; !keptA {
		t.Errorf("dependent patterns were reordered: first pattern no longer binds a")
	}
}

func TestIndependentPatternsHelper(t *testing.T) {
	a := map[string]struct{}{"x": {}, "y": {}}
	b := map[string]struct{}{"z": {}}
	if !independentPatterns(a, b) {
		t.Error("disjoint var sets should be independent")
	}
	c := map[string]struct{}{"x": {}}
	if independentPatterns(a, c) {
		t.Error("overlapping var sets must not be treated as independent")
	}
}

func TestCostBasedOrderingMostSelectiveFirst(t *testing.T) {
	g := graph.New()
	// Three independent subpatterns with strictly decreasing selectivity: C (1), B (2), A (5).
	for i := 0; i < 5; i++ { // explicit small loop for a varied count
		if _, err := ExecParams(g, mustParseT(t, `CREATE (:A)`), nil); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2; i++ { // two B nodes
		if _, err := ExecParams(g, mustParseT(t, `CREATE (:B)`), nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ExecParams(g, mustParseT(t, `CREATE (:C)`), nil); err != nil {
		t.Fatal(err)
	}

	pq := mustParseT(t, `MATCH (a:A), (b:B), (c:C) RETURN a`)
	clauses := OptimizeClauses(g, pq.Clauses)
	mc, ok := clauses[0].(MatchClause)
	if !ok || len(mc.Patterns) != 3 {
		t.Fatalf("expected three patterns, got %#v", clauses[0])
	}
	got := []string{}
	for _, p := range mc.Patterns {
		v := patternVars(p)
		switch {
		case hasVar(v, "a"):
			got = append(got, "A")
		case hasVar(v, "b"):
			got = append(got, "B")
		case hasVar(v, "c"):
			got = append(got, "C")
		}
	}
	want := []string{"C", "B", "A"} // most selective first
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("cost-based ordering = %v, want %v", got, want)
	}

	res := runP(t, g, `MATCH (a:A), (b:B), (c:C) RETURN count(*) AS n`, nil)
	if res.RowCount() != 1 || res.Rows[0][0] != int64(5*2*1) {
		t.Fatalf("reordered cartesian result changed: %+v", res.Rows)
	}
}

func hasVar(set map[string]struct{}, v string) bool {
	_, ok := set[v]
	return ok
}
