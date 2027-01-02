package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// A MATCH that continues at the end of a repeated path keeps the path.
func TestMatchAfterARepeatedPath(t *testing.T) {
	g := graph.New()
	run(t, g, `CREATE (a:A {id: 1})-[:R]->(b:B {id: 2})-[:S]->(:C {id: 3}), (a)-[:R]->(:A {id: 4})-[:R]->(b)`)
	for query, want := range map[string]int{
		`MATCH (a:A) ((u)-[:R]->()){1,2} (b:B) MATCH (b)-[:S]->(c) RETURN a.id, c.id`: 3,
		`MATCH (a) ((u)-[:R]->()){1,2} (b:B) MATCH (b)-[:S]->(c) RETURN c.id`:         3,
		`MATCH ((u)-[:R]->(v)){1,2} (b:B) MATCH (b)-[:S]->(c) RETURN size(u), c.id`:   3,
		`MATCH (b:B) MATCH (b)-[:S]->(c) RETURN c.id`:                                 1,
	} {
		if result := run(t, g, query); len(result.Rows) != want {
			t.Errorf("%s: %v, want %d rows", query, result.Rows, want)
		}
	}
}
