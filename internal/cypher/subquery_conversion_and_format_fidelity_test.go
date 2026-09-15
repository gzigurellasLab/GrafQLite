package cypher

import (
	"testing"

	"github.com/gzigurella/GrafQLite/internal/graph"
)

// TestBarePatternSubquery verifies the compact subquery form where a bare
// pattern body is treated as an implicit MATCH, e.g. exists { (n)-->() }.
func TestBarePatternSubquery(t *testing.T) {
	g := graph.New()
	if _, err := g.AddNode([]string{"Person"}, graph.Properties{"name": "Alice"}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddNode([]string{"Person"}, graph.Properties{"name": "Bob"}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddRel("KNOWS", 0, 1, nil); err != nil {
		t.Fatal(err)
	}
	res := run(t, g, `MATCH (n:Person) WHERE EXISTS { (n)-[:KNOWS]->() } RETURN n.name AS who`)
	got := col(res, 0)
	if len(got) != 1 || got[0] != "Alice" {
		t.Errorf("bare-pattern exists subquery: got %#v want [Alice]", got)
	}
}

// TestConversionCoercion verifies toInteger/toFloat/toBoolean coerce inputs the
// way Neo4j does, including truncation and null passthrough.
func TestConversionCoercion(t *testing.T) {
	g := fixture(t)
	if got := col(run(t, g, `RETURN toInteger(25.7)`), 0)[0]; got != int64(25) {
		t.Errorf("toInteger(25.7): got %#v want 25", got)
	}
	if got := col(run(t, g, `RETURN toInteger("-12")`), 0)[0]; got != int64(-12) {
		t.Errorf(`toInteger("-12"): got %#v want -12`, got)
	}
	if got := col(run(t, g, `RETURN toFloat("3.5")`), 0)[0]; got != 3.5 {
		t.Errorf(`toFloat("3.5"): got %#v want 3.5`, got)
	}
	if got := col(run(t, g, `RETURN toBoolean(1)`), 0)[0]; got != true {
		t.Errorf("toBoolean(1): got %#v want true", got)
	}
	if got := col(run(t, g, `RETURN toBoolean(0)`), 0)[0]; got != false {
		t.Errorf("toBoolean(0): got %#v want false", got)
	}
	if got := col(run(t, g, `RETURN toInteger(null)`), 0)[0]; got != nil {
		t.Errorf("toInteger(null): got %#v want null", got)
	}
	if got := col(run(t, g, `RETURN toString(123)`), 0)[0]; got != "123" {
		t.Errorf(`toString(123): got %#v want "123"`, got)
	}
}

// TestFormatFunction verifies printf-style string formatting matches Neo4j's
// format() for the common specifiers.
func TestFormatFunction(t *testing.T) {
	g := fixture(t)
	cases := []struct{ q, want string }{
		{`RETURN format("%s-%d", "x", 41)`, "x-41"},
		{`RETURN format("%f", 2.5)`, "2.500000"},
	}
	for _, c := range cases {
		got := col(run(t, g, c.q), 0)[0]
		if got != c.want {
			t.Errorf("%s: got %#v want %q", c.q, got, c.want)
		}
	}
}
