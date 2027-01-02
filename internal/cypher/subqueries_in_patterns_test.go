package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// A subquery or a pattern comprehension in a pattern can use variables that
// come later in the pattern. The numbers are those of Neo4j 2026.11.
func TestSubqueriesInPatternsSeeTheWholePattern(t *testing.T) {
	g := graph.New()
	run(t, g, `CREATE (a:A {id: 1, k: 1, v: 1}), (b:A:B {id: 2, k: 2, v: 1}), (c:B {id: 3, k: 1}), (d:C {id: 4, v: 2}), (e {id: 5, k: 3}), (f:A {id: 6}),
		(a)-[:R {w: 1}]->(b), (a)-[:R {w: 2}]->(c), (b)-[:S {w: 1}]->(c), (c)-[:R]->(a), (d)-[:S {w: 3}]->(d), (b)-[:R {w: 1}]->(d), (a)-[:S]->(b), (e)-[:R {w: 2}]->(a)`)
	for query, want := range map[string]int64{
		`MATCH ANY 2 (p = (n1:A)-[r2]->(n3) ((a4)-[r6:R]-(b5) WHERE size([(a4)-->(n8) | r6.w]) < b5.id){1} (n9:!A)) RETURN count(*)`:  2,
		`MATCH ANY 9 ((a4)-[r6]-(b5) WHERE size([(a4)-->(n8) WHERE n8.id = r6.w | 1]) < b5.id){1} RETURN count(*)`:                    15,
		`MATCH p = SHORTEST GROUP ((a4)-[r6]-(b5) WHERE size([(a4)-->(n8) WHERE n8.id > r6.w | 1]) > a4.v){1,2} (:B) RETURN count(*)`: 3,
		`MATCH p = SHORTEST GROUP ((a4)-[r6]-(b5) WHERE a4.id < COUNT { (b5)-->(n8) WHERE n8.id > r6.w }){1,2} RETURN count(*)`:       2,
		`MATCH p = ALL SHORTEST ((a4)-[r6]-(b5) WHERE EXISTS { (b5)--(n8) WHERE n8.id = r6.w + a4.k } ){1,3} RETURN count(*)`:         3,
		`MATCH (a4)-[r6 WHERE r6.w < size([(a4)-->(n8) WHERE n8.k = b5.k | 1])]->(b5) RETURN count(*)`:                                1,
		`MATCH (a4 WHERE a4.id < COUNT { (a4)--(n8) WHERE n8.k = b5.k })-[r6]->(b5) RETURN count(*)`:                                  4,
		`MATCH (a WHERE EXISTS { (a)-[:R]->(b) }), (b:B) WHERE b.k = 2 RETURN count(*)`:                                               1,
		`MATCH (a WHERE EXISTS { (a)-[:R]->(b) })--(b:B) WHERE b.k = 2 RETURN count(*)`:                                               2,
		`MATCH (a WHERE EXISTS { (a)-[:R]->(b) }), (b:B) RETURN count(*)`:                                                             2,
		`MATCH (a WHERE EXISTS { (a)-[:R]->(b) })--(b:B) RETURN count(*)`:                                                             4,
		`MATCH (a WHERE size([(a)-[:R]->(b) | 1]) > 0)--(b:B) RETURN count(*)`:                                                        4,
		`MATCH (a WHERE a.k < b.k), (b:B) RETURN count(*)`:                                                                            2,
		`MATCH (a WHERE a.k < b.k)--(b:B) RETURN count(*)`:                                                                            3,
	} {
		if got := run(t, g, "CYPHER 25 "+query).Rows[0][0]; got != want {
			t.Errorf("%s: got %v, want %d", query, got, want)
		}
	}
}
