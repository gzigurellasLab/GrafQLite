package cypher

import (
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// COUNT and EXISTS of the relationships of a node agree with MATCH, and do not
// read the nodes at the other ends.
func TestCountsOfRelationshipsOfANode(t *testing.T) {
	engine := &countedReads{InMemoryStorage: graph.NewInMemory()}
	g := graph.NewWithEngine(engine)
	for i := range 20 {
		if _, err := g.AddNode([]string{"A"}, graph.Properties{"id": int64(i)}); err != nil {
			t.Fatal(err)
		}
	}
	for range 200 { // with loops and repeated relationships
		if _, err := g.AddRel([]string{"R", "S", "T"}[rand.IntN(3)], rand.Uint64N(18), rand.Uint64N(18), nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, pattern := range []string{
		"(a)-->()", "(a)<--()", "(a)--()", "(a)-[:R]->()", "(a)<-[:R|S]-()", "(a)-[:R|R]-()", "()-[:S]->(a)", "()-[]-(a)", "(a)-[r:T]->(b)", "(a)-[:X]->()",
	} {
		want := map[string]int{}
		for _, row := range run(t, g, "MATCH "+pattern+" RETURN a.id, count(*)").Rows {
			want[fmt.Sprint(row[0])] = int(row[1].(int64))
		}
		engine.reads = 0
		rows := run(t, g, "MATCH (a:A) RETURN a.id, COUNT { "+pattern+" }, EXISTS { "+pattern+" }, COUNT { MATCH "+pattern+" RETURN a }").Rows
		for _, row := range rows {
			count := want[fmt.Sprint(row[0])]
			if fmt.Sprint(row[1:]) != fmt.Sprint([]any{count, count > 0, count}) {
				t.Errorf("%s of node %v: %v, want %d", pattern, row[0], row[1:], count)
			}
		}
		if len(rows) != 20 || engine.reads > 100 {
			t.Errorf("%s: %d rows, %d elements read", pattern, len(rows), engine.reads)
		}
	}
	run(t, g, "MATCH (a:A {id: 19}) CREATE (a)-[:R]->(:B)-[:R]->(:B)")
	for _, test := range [][2]string{
		{"OPTIONAL MATCH (a:X) RETURN COUNT { (a)-->() }, EXISTS { (a)-->() }", "[[0 false]]"},
		{"MATCH (a:A {id: 19}) RETURN COUNT { (a)-->(:B) }, COUNT { (a)-->(:C) }, COUNT { (a)-->()-->() }, COUNT { ()-->() } > 200", "[[1 0 1 true]]"},
		{"MATCH (a:A {id: 19})-->(b) RETURN COUNT { (a)-->(b) }, COUNT { (b)-->(a) }, COUNT { (a)-->(a) }", "[[1 0 0]]"},
		{"MATCH (a:A {id: 19})-[r]->() RETURN COUNT { (a)-[r]->() }, COUNT { (a)<-[r]-() }", "[[1 0]]"},
		{"MATCH (a:A {id: 19}) RETURN COUNT { MATCH (a)-->() RETURN 1 LIMIT 0 }, COUNT { (a)-->() WHERE false }", "[[0 0]]"},
	} {
		if rows := fmt.Sprint(run(t, g, test[0]).Rows); rows != test[1] {
			t.Errorf("%s: %s, want %s", test[0], rows, test[1])
		}
	}
}
