package cypher

import (
	"testing"

	"github.com/gzigurella/GrafQLite/internal/graph"
)

func mustParse(t *testing.T, src string) *Query {
	t.Helper()
	q, err := Parse(src)
	if err != nil {
		t.Fatalf("parse %q: %v", src, err)
	}
	return q
}

func seedPeople(t *testing.T, g *graph.Graph) {
	t.Helper()
	for _, q := range []string{
		`CREATE (:Person {name: "Alice", age: 30})`,
		`CREATE (:Person {name: "Bob", age: 41})`,
	} {
		if _, err := ExecParams(g, mustParse(t, q), nil); err != nil {
			t.Fatalf("seed %q: %v", q, err)
		}
	}
}

func TestMatchUsesIndexPointLookup(t *testing.T) {
	g := graph.New()
	seedPeople(t, g)

	res := runP(t, g, `MATCH (n:Person {name: "Alice"}) RETURN n.name AS name, n.age AS age`, nil)
	if res.RowCount() != 1 || res.Rows[0][0] != "Alice" || res.Rows[0][1] != int64(30) {
		t.Fatalf("index-backed match returned %+v", res.Rows)
	}

	// A second equality constraint that the index cannot use alone (age) must still narrow correctly.
	res = runP(t, g, `MATCH (n:Person {name: "Bob", age: 41}) RETURN n.name AS name`, nil)
	if res.RowCount() != 1 || res.Rows[0][0] != "Bob" {
		t.Fatalf("two-constraint index match returned %+v", res.Rows)
	}
}

func TestMatchIndexFallbackOnEmptyProbe(t *testing.T) {
	g := graph.New()
	seedPeople(t, g)

	// No Person has age 999: the point lookup comes back empty and must fall back to a full label scan,
	// which then filters everything out. Result is simply no rows (no error).
	res := runP(t, g, `MATCH (n:Person {age: 999}) RETURN n.name AS name`, nil)
	if res.RowCount() != 0 {
		t.Fatalf("expected no matches for age 999, got %+v", res.Rows)
	}

	// A present value still resolves through the same code path.
	res = runP(t, g, `MATCH (n:Person {age: 41}) RETURN n.name AS name`, nil)
	if res.RowCount() != 1 || res.Rows[0][0] != "Bob" {
		t.Fatalf("index fallback match for age 41 returned %+v", res.Rows)
	}
}

func TestMatchNumericCoercionStillMatches(t *testing.T) {
	g := graph.New()
	if _, err := ExecParams(g, mustParse(t, `CREATE (:Num {v: 5})`), nil); err != nil {
		t.Fatal(err)
	}
	// Stored as int64; querying with an equivalent integer literal resolves via the index.
	res := runP(t, g, `MATCH (n:Num {v: 5}) RETURN n.v AS v`, nil)
	if res.RowCount() != 1 || res.Rows[0][0] != int64(5) {
		t.Fatalf("int equality match returned %+v", res.Rows)
	}
}

func TestNodeIndexProbeSelection(t *testing.T) {
	g := graph.New()
	cases := []struct {
		name string
		ne   NodeElem
		want bool
	}{
		{"no props", NodeElem{Labels: []string{"A"}}, false},
		{"multi label", NodeElem{Labels: []string{"A", "B"}, Props: map[string]Expr{"k": LitExpr{Val: 1}}}, false},
		{"param not literal", NodeElem{Labels: []string{"A"}, Props: map[string]Expr{"k": ParamExpr{Name: "$p"}}}, false},
		{"literal probe", NodeElem{Labels: []string{"A"}, Props: map[string]Expr{"k": LitExpr{Val: 1}}}, true},
	}
	for _, c := range cases {
		_, _, _, ok := nodeIndexProbe(g, c.ne)
		if ok != c.want {
			t.Errorf("nodeIndexProbe(%s) = %v, want %v", c.name, ok, c.want)
		}
	}
}

func TestNodeIndexProbePrefersMostSelective(t *testing.T) {
	g := graph.New()
	// Two constraints on the same label; "rare" matches one node, "common" matches two. The probe should
	// pick "rare" (lower cardinality).
	for _, q := range []string{
		`CREATE (:P {rare: "x", common: "a"})`,
		`CREATE (:P {rare: "y", common: "b"})`,
		`CREATE (:P {rare: "z", common: "a"})`, // makes common="a" match two nodes
	} {
		if _, err := ExecParams(g, mustParse(t, q), nil); err != nil {
			t.Fatal(err)
		}
	}
	ne := NodeElem{Labels: []string{"P"}, Props: map[string]Expr{
		"common": LitExpr{Val: "a"}, // cardinality 2
		"rare":   LitExpr{Val: "x"}, // cardinality 1
	}}
	label, key, val, ok := nodeIndexProbe(g, ne)
	if !ok || label != "P" || key != "rare" || val != "x" {
		t.Fatalf("nodeIndexProbe picked (%s,%s=%v), want (P,rare=x)", label, key, val)
	}
}
