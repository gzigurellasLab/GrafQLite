package cypher

import (
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// Expected rows are those of Neo4j 2026.11.
func TestRepeatedRelationshipVariables(t *testing.T) {
	g := graph.New()
	run(t, g, `CREATE (a {n: 'a'})-[:K {i: 1}]->(b {n: 'b'})-[:L {i: 2}]->(c {n: 'c'}), (b)-[:S {i: 3}]->(b)`)
	for _, test := range []struct {
		query string
		want  [][]any
	}{
		{`MATCH (a)-[r]-(b)-[r]-(c) RETURN a.n`, nil},
		{`MATCH (a)-[r]-(b), (c)-[r]-(d) RETURN a.n`, nil},
		{`MATCH (a)-[r*1..2]->(b)-[r*1..2]->(c) RETURN a.n`, nil},
		{`MATCH TRAIL (a)-[r]-(b)-[r]-(c) RETURN a.n`, nil},
		{`MATCH (a)-[r]-(b)-[r]-(c) RETURN count(*)`, [][]any{{int64(0)}}},
		{`OPTIONAL MATCH (a)-[r]-(b)-[r]-(c) RETURN a, r`, [][]any{{nil, nil}}},
		{`MATCH (a) WHERE EXISTS { (a)-[r]-(b)-[r]-(c) } RETURN a.n`, nil},
		{`MATCH (a {n: 'a'}) RETURN [(a)-[r]-(b)-[r]-(c) | b.n]`, [][]any{{[]any{}}}},
		{`MATCH (a)-[r:K]->(b) MATCH (b)-[r]-(c)-[r]-(d) RETURN a.n`, nil},
		{`MATCH ((a)-[r]-(b)-[r]-(c)){1,2} RETURN size(a)`, nil},
		{`MATCH ((a)-[r]-(b)-[s]-(c)-[r]-(d)){1,2} RETURN size(a)`, nil},
		{`MATCH ANY SHORTEST ((a)-[r]-(b)-[r]-(c)){1,2} RETURN size(a)`, nil},

		{`MATCH REPEATABLE ELEMENTS (a)-[r]-(b)-[r]-(c) RETURN a.n, b.n, c.n ORDER BY a.n, b.n`,
			[][]any{{"a", "b", "a"}, {"b", "a", "b"}, {"b", "b", "b"}, {"b", "c", "b"}, {"c", "b", "c"}}},
		{`MATCH REPEATABLE ELEMENTS (a)-[r]->(b), (c)<-[r]-(d) RETURN a.n, b.n, c.n, d.n ORDER BY a.n, b.n`,
			[][]any{{"a", "b", "b", "a"}, {"b", "b", "b", "b"}, {"b", "c", "c", "b"}}},
		{`MATCH REPEATABLE ELEMENTS (a)-[r:K]->(b), (c)-[r {i: 1}]->(d) RETURN a.n, d.n`, [][]any{{"a", "b"}}},
		{`MATCH REPEATABLE ELEMENTS (a)-[r:K]->(b), (c)-[r:L]->(d) RETURN a.n, d.n`, nil},
		{`MATCH REPEATABLE ELEMENTS (a {n: 'a'})-[r*2]->(b), (c)-[r*1..2]->(d) RETURN a.n, size(r), d.n ORDER BY d.n`,
			[][]any{{"a", int64(2), "b"}, {"a", int64(2), "c"}}},
		{`MATCH REPEATABLE ELEMENTS ((a)-[r]-(b)-[r]-(c)){1} RETURN size(a), size(r), r[0].i ORDER BY r[0].i`,
			[][]any{{int64(1), int64(1), int64(1)}, {int64(1), int64(1), int64(1)}, {int64(1), int64(1), int64(2)}, {int64(1), int64(1), int64(2)}, {int64(1), int64(1), int64(3)}}},
		{`MATCH REPEATABLE ELEMENTS p = ({n: 'a'}) ((a)-[t]-(b)-[t]-(c)-[t]-(d)){1} RETURN size(t), length(p)`, [][]any{{int64(1), int64(3)}}},
	} {
		got := run(t, g, "CYPHER 25 "+test.query).Rows
		if len(got) != len(test.want) || len(got) != 0 && !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s = %v, want %v", test.query, got, test.want)
		}
	}
}

// Our MATCH also has the path mode TRAIL beside REPEATABLE ELEMENTS.
func TestTrailInMatchWithRepeatableElements(t *testing.T) {
	g := graph.New()
	run(t, g, `CREATE ()-[:K]->()`)
	for query, want := range map[string]int64{
		`MATCH REPEATABLE ELEMENTS TRAIL (a)-[r]-(b)-[s]-(c) RETURN count(*)`:            0,
		`MATCH REPEATABLE ELEMENTS TRAIL (a)-[r]-(b), TRAIL (c)-[s]-(d) RETURN count(*)`: 4,
		`MATCH REPEATABLE ELEMENTS (a)-[r]-(b)-[s]-(c) RETURN count(*)`:                  2,
		`MATCH REPEATABLE ELEMENTS TRAIL (a) (()-[r]-()){2} (c) RETURN count(*)`:         0,
		`OPTIONAL MATCH REPEATABLE ELEMENTS TRAIL (a)-[r]-(b)-[s]-(c) RETURN count(r)`:   0,
	} {
		if got := run(t, g, "CYPHER 25 "+query).Rows[0][0]; got != want {
			t.Errorf("%s = %v, want %d", query, got, want)
		}
	}
}

func TestRepeatedRelationshipVariablesInCreate(t *testing.T) {
	runErr(t, graph.New(), `CYPHER 25 CREATE (a)-[r:K]->(b)-[r:K]->(c)`)
}
