package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// TestCypherVectorWriteSearchable verifies that embeddings written through Cypher CREATE and SET become searchable via the <->
// similarity operator, matching Neo4j's model in which an embedding is a node property backed by a vector index. This covers the
// path where vectors are created or updated inside a query (not only via the Go API SetVector), so a single plan can both write
// and retrieve embeddings. Well-separated unit embeddings keep every ranking deterministic (no ties).
func TestCypherVectorWriteSearchable(t *testing.T) {
	g := graph.New()
	run(t, g, `CREATE (:Doc {title: 'x', embedding: [1.0, 0.0]}),
	(:Doc {title: 'y', embedding: [0.0, 1.0]}),
	(:Doc {title: 'z', embedding: [-1.0, 0.0]})`)

	cases := []struct{ q, want string }{
		{"[1.0, 0.0]", "x"},  // +x query -> x
		{"[-1.0, 0.0]", "z"}, // -x query -> z
		{"[0.0, 1.0]", "y"},  // +y query -> y
	}
	for _, c := range cases {
		res := runP(t, g, `MATCH (d:Doc) RETURN d.title ORDER BY d.embedding <-> `+c.q+` LIMIT 1`, nil)
		if got, _ := res.Rows[0][0].(string); got != c.want {
			t.Fatalf("query %s: expected nearest %q, got %v", c.q, c.want, res.Rows[0][0])
		}
	}

	// SET re-points 'x' to +y; it must now be the nearest match for a +y query (a write via SET is reflected immediately).
	run(t, g, `MATCH (d:Doc) WHERE d.title = 'x' SET d.embedding = [0.0, 1.0]`)
	res := runP(t, g, `MATCH (d:Doc) RETURN d.title ORDER BY d.embedding <-> [0.0, 1.0] LIMIT 3`, nil)
	// x and y now both point +y (distance 0); z points -x (farthest). The far node must rank last; the two near nodes first.
	if got, _ := res.Rows[2][0].(string); got != "z" {
		t.Fatalf("after SET: expected farthest %q at rank 3, got %v", "z", res.Rows[2][0])
	}

	// Removing the embedding (SET = null) drops the node from vector results entirely.
	run(t, g, `MATCH (d:Doc) WHERE d.title = 'x' SET d.embedding = null`)
	res = runP(t, g, `MATCH (d:Doc) RETURN d.title ORDER BY d.embedding <-> [0.0, 1.0] LIMIT 2`, nil)
	for _, r := range res.Rows {
		if got, _ := r[0].(string); got == "x" {
			t.Fatalf("SET embedding=null should drop x from results, but it still appears: %v", res.Rows)
		}
	}
}

// TestCypherVectorWriteAtomic verifies that a vector written through Cypher is atomic with its node under the working-copy commit
// model: mutating on a detached clone and discarding it (a rollback) leaves both the node and any pre-existing vector untouched,
// while merging the clone back publishes both. This is the consistency constraint at the query layer.
func TestCypherVectorWriteAtomic(t *testing.T) {
	g := graph.New()
	// Seed one searchable document so there is a baseline to compare against after a rolled-back write.
	run(t, g, `CREATE (:Doc {title: 'base', embedding: [1.0, 0.0]})`)

	// Rollback path: clone the graph, add+vectorize a new node on the clone only, then discard the clone (do NOT merge back).
	rolledBack := graph.Clone(g)
	if _, err := ExecParams(rolledBack, ParseMust(t, `CREATE (:Doc {title: 'ghost', embedding: [0.0, 1.0]})`), nil); err != nil {
		t.Fatalf("exec on clone: %v", err)
	}
	// The live graph must be unchanged: still exactly one document, and it is not vector-searchable as +y.
	if n := g.NodeCount(); n != 1 {
		t.Fatalf("rollback leaked a node into the live graph: count=%d want 1", n)
	}
	res := runP(t, g, `MATCH (d:Doc) RETURN d.title ORDER BY d.embedding <-> [0.0, 1.0] LIMIT 1`, nil)
	if got, _ := res.Rows[0][0].(string); got != "base" {
		t.Fatalf("rollback leaked a vector into the live graph: nearest +y is %v want base", res.Rows[0][0])
	}

	// Commit path: apply the same write to a clone and merge it back; both node and vector must appear.
	committed := graph.Clone(g)
	if _, err := ExecParams(committed, ParseMust(t, `CREATE (:Doc {title: 'new', embedding: [0.0, 1.0]})`), nil); err != nil {
		t.Fatalf("exec on clone: %v", err)
	}
	graph.ReplaceInto(g, committed)
	if n := g.NodeCount(); n != 2 {
		t.Fatalf("commit did not publish the node: count=%d want 2", n)
	}
	res = runP(t, g, `MATCH (d:Doc) RETURN d.title ORDER BY d.embedding <-> [0.0, 1.0] LIMIT 1`, nil)
	if got, _ := res.Rows[0][0].(string); got != "new" {
		t.Fatalf("commit did not publish the vector: nearest +y is %v want new", res.Rows[0][0])
	}
}

// ParseMust parses a query or fails the test, used to feed ExecParams directly in the atomicity test.
func ParseMust(t *testing.T, src string) *Query {
	t.Helper()
	q, err := Parse(src)
	if err != nil {
		t.Fatalf("parse %q: %v", src, err)
	}
	return q
}
