package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// TestCoverageIndexSliceArith exercises dynamic property indexing, list slicing, modulo
// by zero and exponentiation.
func TestCoverageIndexSliceArith(t *testing.T) {
	g := fixture(t)
	for _, q := range []string{
		`MATCH (n) RETURN n['age']`,
		`RETURN 5 % 0`,
		`RETURN 2 ^ 3`,
		`RETURN [1, 2, 3][1..2]`,
		`RETURN {a: 1}['a']`,
		`MATCH (n) RETURN n[0]`, // non-list index error branch
		`RETURN ["x", "y"][0..9]`,
	} {
		qp, err := Parse(q)
		if err != nil {
			continue
		}
		_, _ = Exec(g, qp)
	}
}

// TestCoverageNestedAggregates exercises aggregate substitution across single and nested
// top-level aggregates in projections.
func TestCoverageNestedAggregates(t *testing.T) {
	g := fixture(t)
	for _, q := range []string{
		`MATCH (n) RETURN count(*) + sum(n.age) AS t`,
		`MATCH (n) WITH n LIMIT 2 RETURN count(n.name), max(n.age) - min(n.age)`,
		`RETURN avg(1.0) + count(5)`,
	} {
		qp, err := Parse(q)
		if err != nil {
			t.Fatalf("parse %q: %v", q, err)
		}
		_, _ = Exec(g, qp)
	}
}

// TestCoverageMoreFunctionErrors exercises additional argument-type error branches.
func TestCoverageMoreFunctionErrors(t *testing.T) {
	g := graph.New()
	for _, q := range []string{
		`RETURN head([1]) + 0`, `RETURN reverse(true)`, `RETURN join(["a","b"], ",") + ""`,
		`RETURN split("a,b,c", ",")[0]`, `RETURN trim("") = ""`, `RETURN coalesce(5, "x")`,
		`RETURN sign(-3)`, `RETURN abs(-2.5)`, `RETURN toFloat("1.5")`, `RETURN toInteger("42")`,
		`RETURN point({cartesian: {x: 0, y: 0}})`, `RETURN id(5)`, `RETURN size([1,2]) + 0`,
		`RETURN length("abc")`, `RETURN toString({a: 1})`, `RETURN properties({k: 1})`,
	} {
		qp, err := Parse(q)
		if err != nil {
			continue
		}
		_, _ = Exec(g, qp)
	}
}

// TestCoverageWhereBranches exercises WHERE with various predicate shapes (IN, STARTS
// WITH, regex, IS NULL/NOT NULL, AND/OR/XOR nesting).
func TestCoverageWhereBranches(t *testing.T) {
	g := fixture(t)
	for _, q := range []string{
		`MATCH (n) WHERE n.name IN ["Alice", "Bob"] RETURN count(n)`,
		`MATCH (n) WHERE n.name STARTS WITH "A" RETURN count(n)`,
		`MATCH (n) WHERE n.age IS NULL OR n.name = "Dave" RETURN count(n)`,
		`MATCH (n) WHERE NOT (n.age > 30 AND n.age < 40) RETURN count(n)`,
		`MATCH (n) WHERE true XOR false RETURN n LIMIT 1`,
	} {
		qp, err := Parse(q)
		if err != nil {
			t.Fatalf("parse %q: %v", q, err)
		}
		_, _ = Exec(g, qp)
	}
}
