package cypher

import (
	"reflect"
	"testing"
)

// TestStringEscapes verifies backslash escape sequences in string literals are
// decoded exactly as Neo4j does.
func TestStringEscapes(t *testing.T) {
	g := fixture(t)
	cases := []struct{ q, want string }{
		{`RETURN "a\nb"`, "a\nb"},
		{`RETURN "tab\there"`, "tab\there"},
		{`RETURN "back\\slash"`, `back\slash`},
		{`RETURN "quo\"te"`, `quo"te`},
		{`RETURN "\u0041BC"`, "ABC"},
		{`RETURN ""`, ""},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		got := col(res, 0)[0]
		if got != c.want {
			t.Errorf("%s: got %#v want %q", c.q, got, c.want)
		}
	}
}

// TestCrossTypeComparison verifies equality and ordering across heterogeneous
// value types follow Neo4j's type-rank rules (incompatible types are unequal;
// comparisons against null yield null).
func TestCrossTypeComparison(t *testing.T) {
	g := fixture(t)
	if got := col(run(t, g, `RETURN 1 = true`), 0)[0]; got != false {
		t.Errorf("1 = true: got %v want false", got)
	}
	if got := col(run(t, g, `RETURN "a" = 1`), 0)[0]; got != false {
		t.Errorf("\"a\" = 1: got %v want false", got)
	}
	if got := col(run(t, g, `RETURN [1,2] = [2,1]`), 0)[0]; got != false {
		t.Errorf("[1,2]=[2,1]: got %v want false", got)
	}
	if got := col(run(t, g, `RETURN [1,2] = [1,2]`), 0)[0]; got != true {
		t.Errorf("[1,2]=[1,2]: got %v want true", got)
	}
	if got := col(run(t, g, `RETURN 1 < null`), 0)[0]; got != nil {
		t.Errorf("1 < null: got %#v want null", got)
	}
	if got := col(run(t, g, `RETURN null is null`), 0)[0]; got != true {
		t.Errorf("null is null: got %v want true", got)
	}
}

// TestDurationStringForms verifies duration construction and canonical string
// rendering across fractional, negative, and multi-unit inputs.
func TestDurationStringForms(t *testing.T) {
	g := fixture(t)
	cases := []struct{ q, want string }{
		{`RETURN toString(duration({months:14}))`, "P1Y2M"},
		{`RETURN toString(duration({days:-1}))`, "P-1D"},
		{`RETURN toString(duration('P1Y2M3DT4H5M6S'))`, "P1Y2M3DT4H5M6S"},
		{`RETURN toString(duration("PT0.5S"))`, "PT0.5S"},
	}
	for _, c := range cases {
		got := col(run(t, g, c.q), 0)[0]
		if got != c.want {
			t.Errorf("%s: got %#v want %q", c.q, got, c.want)
		}
	}
}

// TestSubqueryExists verifies EXISTS / NOT EXISTS subqueries filter rows using
// the outer variable in scope.
func TestSubqueryExists(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `MATCH (n:Person) WHERE EXISTS { MATCH (n)-[:KNOWS]->(m) } RETURN n.name AS who ORDER BY who`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"Alice", "Dave"}) {
		t.Errorf("EXISTS outgoing KNOWS: got %#v want [Alice Dave]", got)
	}
	res = run(t, g, `MATCH (n:Person) WHERE NOT EXISTS { MATCH (n)<-[:KNOWS]-(m) } RETURN n.name AS who ORDER BY who`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"Dave"}) {
		t.Errorf("NOT EXISTS incoming KNOWS: got %#v want [Dave]", got)
	}
}
