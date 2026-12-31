package db

import (
	"fmt"
	"testing"
)

// A MATCH must find the same as one that may repeat relationships and excludes
// the repeated ones itself.
func TestPatternsShareNoRelationship(t *testing.T) {
	d := openTestDB(t)
	mustQuery(t, d, `CREATE (a:A {k: 1}), (b:A:B {k: 2}), (c:B {k: 3}), (d:C {k: 4}), (e {k: 5}),
		(a)-[:R {w: 1}]->(b), (a)-[:R {w: 2}]->(c), (b)-[:S {w: 1}]->(c), (c)-[:R {w: 4}]->(a), (d)-[:S {w: 3}]->(d), (b)-[:R {w: 1}]->(d), (a)-[:S {w: 5}]->(b), (e)-[:R {w: 2}]->(a)`)
	firsts := []string{"(x1)-[r1]->(x2)", "(x1:C)<-[r1]-(x2)", "(x1:B)-[r1]-(x2)", "(x1)-[r1:R]->(x2)", "(x1:A)-[r1:R|S]-(x2)-[r3]-(x3)", "(x1)-[r1 {w: 1}]->(x2)"}
	seconds := []string{"()-[r2]->()", "(y1)-[r2:R]->(y2)", "()-[r2:R]->(:B)", "()<-[r2:S]-(:A)", "(y1)-[r2:R|S]-(y2)", "(y1)-[r2:R]->(y1)", "(y1:A)-[r2 {w: 1}]->(y2)", "(x1)-[r2]-(y2)", "(x1)-[r2:R]->(x2)", "(y1)-[r2:R]-(x2)", "(:A)-[r2:R]->(x1:B)", "(y1)-[r2:R WHERE r2.w > 1]->()"}
	count := func(query string) any {
		t.Helper()
		result, err := d.Query(query)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return result.Rows[0][0]
	}
	compare := func() {
		t.Helper()
		for _, first := range firsts {
			for _, second := range seconds {
				for _, where := range []string{"true", "r2.w >= 2", "r1.w = r2.w", "x1.k > 1"} {
					others := ""
					if first == firsts[4] {
						others = "AND r1 <> r3 AND r3 <> r2"
					}
					for _, patterns := range []string{first + ", " + second, second + ", " + first} {
						got := count(fmt.Sprintf("CYPHER 25 MATCH %s WHERE %s RETURN count(*)", patterns, where))
						want := count(fmt.Sprintf("CYPHER 25 MATCH REPEATABLE ELEMENTS %s WHERE %s AND r1 <> r2 %s RETURN count(*)", patterns, where, others))
						if got != want {
							t.Errorf("MATCH %s WHERE %s: got %v, want %v", patterns, where, got, want)
						}
					}
				}
			}
		}
	}
	compare()
	mustQuery(t, d, "CREATE INDEX FOR ()-[r:R]-() ON (r.w)")
	mustQuery(t, d, "CREATE INDEX FOR (n:A) ON (n.k)")
	compare()
}
