package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// TestCoverageMalformedCorpus feeds a broad corpus of malformed and edge-case queries
// through the parser/executor to exercise error-handling branches across clauses,
// expressions and functions. Each input must not panic; parse/exec errors are expected.
func TestCoverageMalformedCorpus(t *testing.T) {
	g := fixture(t)
	bad := []string{
		// Clause-level truncations / bad tokens.
		"RETURN", "MATCH (n)", "WHERE x = 1 RETURN x", "RETURN WHERE 1",
		"MATCH (n) WHERE ", "MATCH (n) WHERE AND RETURN n",
		"MATCH (n) WITH", "MATCH (n) WITH n AS", "MATCH (n) RETURN ORDER BY",
		"MATCH (n) RETURN SKIP 5", "MATCH (n) RETURN LIMIT x",
		"CREATE (a:)", "MERGE (a) ON", "SET n.x", "REMOVE n",
		"DELETE", "FOREACH (x IN [1,2] |", "CALL { } RETURN 1",
		"MATCH (n)--() WHERE", "OPTIONAL MATCH (n) WHERE AND",
		// Expression-level bad forms.
		`RETURN 1 +`, `RETURN + - 1`, `RETURN ^ 2`, `RETURN 5 ^ ^ 3`,
		`RETURN [1,2] `, `RETURN {a:}`, `RETURN ()`, `RETURN n..m`,
		`RETURN 1 .. 2 .. 3`, `RETURN "unterminated`, `RETURN [1, 2`,
		`RETURN (5) +`, `RETURN - + 5`, `RETURN NOT NOT 5`,
		// Pattern element bad prop maps / types.
		"MATCH (a {x: })-", "MATCH (a:T)-[r]->(b {", "MATCH ()-[r:A|B]->()",
		"MATCH (n) WHERE n IN ", "MATCH (n) WHERE [1,2] CONTAINS x AND",
		// Function arity / bad arg expressions that still parse.
		`RETURN head()`, `RETURN range(1)`, `RETURN point({x: 1})`,
		`RETURN duration("P") + "a"`, `RETURN date() - time()`,
	}
	for _, q := range bad {
		qp, err := Parse(q)
		if err != nil {
			continue
		}
		_, _ = Exec(g, qp)
	}
}

// TestCoverageClauseSequences exercises multi-clause query shapes (CREATE+SET+DELETE,
// MERGE with both ON clauses, FOREACH, UNWIND, subquery CALL, UNION) so their executor
// and parser paths are taken.
func TestCoverageClauseSequences(t *testing.T) {
	g := graph.New()
	if _, err := g.AddNode([]string{"A"}, nil); err != nil {
		t.Fatal(err)
	}
	seqs := []string{
		`CREATE (a:B {v: 1}) SET a.v = 2 RETURN a.v`,
		`MERGE (m:C {id: 5}) ON CREATE SET m.created = true ON MATCH SET m.touched = true RETURN count(m)`,
		`UNWIND [1, 2, 3] AS x WITH x * 2 AS y RETURN sum(y)`,
		`FOREACH (x IN [1, 2] | CREATE (:F {v: x})) RETURN count(*)`,
		`CREATE (:Seq {a: 1}) WITH 1 AS y MATCH (n:Seq) DELETE n RETURN count(*)`,
		`RETURN 1 AS a UNION RETURN 2 AS a`,
	}
	for _, q := range seqs {
		qp, err := Parse(q)
		if err != nil {
			t.Fatalf("parse %q: %v", q, err)
		}
		if _, err := Exec(g, qp); err != nil {
			t.Fatalf("exec %q: %v", q, err)
		}
	}
}

// TestCoverageListMapSlicing exercises list slicing, list/map comprehensions and the
// range/slice error branches.
func TestCoverageListMapOps(t *testing.T) {
	g := graph.New()
	for _, q := range []string{
		`RETURN [1,2,3][0..2]`, `RETURN [1,2,3][-1..]`, `RETURN [1,2,3][..1]`,
		`WITH [y IN [1,2,3] | y > 1] AS f RETURN f`,
		`UNWIND [{a:1},{b:2}] AS m WITH [m.a + m.b] AS v RETURN v`,
		`RETURN reduce(s = 0, x IN [1,2,3] | s + x)`,
	} {
		qp, err := Parse(q)
		if err != nil {
			t.Fatalf("parse %q: %v", q, err)
		}
		if _, err := Exec(g, qp); err != nil {
			t.Fatalf("exec %q: %v", q, err)
		}
	}
}
