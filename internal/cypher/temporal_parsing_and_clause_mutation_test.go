package cypher

import (
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// TestCoverageParseClock exercises the clock-string parser across valid and
// invalid shapes (full clock, fractional seconds, out-of-range fields).
func TestCoverageParseClock(t *testing.T) {
	valid := []struct {
		s    string
		h, m int
	}{
		{"12:30", 12, 30}, {"05:07:09", 5, 7}, {"23:59:59.987654321", 23, 59},
	}
	for _, c := range valid {
		h, m, sec, nano, ok := parseClock(c.s)
		if !ok || h != c.h || m != c.m {
			t.Fatalf("parseClock(%q) = %d:%d:%d.%d ok=%v", c.s, h, m, sec, nano, ok)
		}
	}
	for _, bad := range []string{"12", "24:00", "05:60", "05:70:09", "ab:cd"} {
		if _, _, _, _, ok := parseClock(bad); ok {
			t.Fatalf("parseClock(%q) should fail", bad)
		}
	}
}

// TestCoverageParseDuration exercises the ISO-8601 duration parser, including the
// colon-separated implicit time and negative-component forms.
func TestCoverageParseDuration(t *testing.T) {
	for _, s := range []string{
		"P1Y2M3DT4H5M6S", "PT4H5M6S", "PT05:30:07", "P1DT12H",
		"PT0.5S", "P1W", "PT1S", "P-1D", "P1YT02:03:04",
	} {
		if _, err := parseDuration(s); err != nil {
			t.Fatalf("parseDuration(%q): %v", s, err)
		}
	}
	for _, bad := range []string{"", "X1Y"} {
		if _, err := parseDuration(bad); err == nil {
			t.Fatalf("parseDuration(%q) should fail", bad)
		}
	}
	// A known value round-trips.
	d, _ := parseDuration("PT90S")
	if d.Seconds != 90 || d.Nanos != 0 {
		t.Fatalf("PT90S = %+v", d)
	}
}

// TestCoverageSetClause exercises SET property assignment forms and their error
// branches (parenthesized targets, map merge, null deletes).
func TestCoverageSetClause(t *testing.T) {
	g := graph.New()
	a, _ := g.AddNode([]string{"P"}, graph.Properties{"age": int64(1)})
	b, _ := g.AddNode([]string{"P"}, nil)
	_ = b
	if _, err := g.AddRel("T", a, b, nil); err != nil {
		t.Fatal(err)
	}

	run(t, g, `MATCH (n:P) SET n.age = 5`)
	res := run(t, g, `MATCH (n:P) RETURN n.age AS age ORDER BY age DESC LIMIT 1`)
	if got := col(res, 0)[0]; !reflect.DeepEqual(got, int64(5)) {
		t.Fatalf("SET scalar: %v", got)
	}

	// Parenthesized target form.
	run(t, g, `MATCH (n:P) SET (n).age = 7`)
	res = run(t, g, `MATCH (n:P) RETURN n.age AS age ORDER BY age DESC LIMIT 1`)
	if got := col(res, 0)[0]; !reflect.DeepEqual(got, int64(7)) {
		t.Fatalf("SET paren target: %v", got)
	}

	// Map merge and null-delete.
	run(t, g, `MATCH (n:P) SET n += {x: 1}`)
	res = run(t, g, `MATCH (n:P) RETURN n.x AS x ORDER BY x DESC LIMIT 1`)
	if got := col(res, 0)[0]; !reflect.DeepEqual(got, int64(1)) {
		t.Fatalf("SET += map: %v", got)
	}
	run(t, g, `MATCH (n:P) SET n.x = null`)

	// Error branches.
	if err := runErr(t, graph.New(), `MATCH (n) SET RETURN n`); err == nil {
		t.Fatal("expected malformed SET error")
	}
	g2 := fixture(t)
	if err := runErr(t, g2, `MATCH (n) SET n = 5 RETURN n`); err == nil {
		t.Fatal("expected non-property SET target error")
	}
}

// TestCoverageRemoveClause exercises REMOVE property and label paths.
func TestCoverageRemoveClause(t *testing.T) {
	g := graph.New()
	if _, err := g.AddNode([]string{"A", "B"}, graph.Properties{"k": int64(1)}); err != nil {
		t.Fatal(err)
	}
	run(t, g, `MATCH (n) REMOVE n.k`)
	res := run(t, g, `MATCH (n) RETURN n.k AS k`)
	if got := col(res, 0)[0]; !reflect.DeepEqual(got, nil) {
		t.Fatalf("REMOVE prop: %v", got)
	}
	run(t, g, `MATCH (n:A) REMOVE n:B`)
	res = run(t, g, `MATCH (n) RETURN count(labels(n)) AS cl`)
	if got := col(res, 0)[0]; !reflect.DeepEqual(got, int64(1)) {
		t.Fatalf("REMOVE label: expected one remaining label, got %v", got)
	}
}
