package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestDirectedRepeatedNodeVariableCountsOnlySelfRelationships(t *testing.T) {
	g := graph.New()
	run(t, g, `CREATE (a:A)-[:LOOP]->(a), ()-[:T]->()`)
	result := run(t, g, `MATCH (n)-[r]->(n) RETURN count(r)`)
	if len(result.Rows) != 1 || result.Rows[0][0] != int64(1) {
		t.Fatalf("directed self-relationship count = %#v, want [[1]]", result.Rows)
	}
}

// The expected reads were measured with PROFILE on Neo4j 5.26 Community.
func TestSlottedAdjacencyReadsFollowRelationshipChains(t *testing.T) {
	build := func(outgoing map[string]int) (*graph.Graph, uint64) {
		g := graph.New()
		node := func() uint64 {
			id, err := g.AddNode(nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			return id
		}
		hub := node()
		for _, typ := range []string{"A", "B", "C", "D"} {
			if _, err := g.AddRel(typ, node(), node(), nil); err != nil {
				t.Fatal(err)
			}
			for range outgoing[typ] {
				if _, err := g.AddRel(typ, hub, node(), nil); err != nil {
					t.Fatal(err)
				}
			}
		}
		return g, hub
	}
	sparse, sparseHub := build(map[string]int{"A": 20, "B": 10, "C": 20})
	dense, denseHub := build(map[string]int{"A": 20, "B": 30, "C": 10})
	for _, test := range []struct {
		name  string
		g     *graph.Graph
		hub   uint64
		dir   graph.Direction
		types []string
		want  int64
	}{
		{name: "sparse reads the whole chain", g: sparse, hub: sparseHub, dir: graph.Outgoing, types: []string{"A"}, want: 51},
		{name: "sparse ignores direction", g: sparse, hub: sparseHub, dir: graph.Incoming, want: 51},
		{name: "unknown type is looked up", g: sparse, hub: sparseHub, dir: graph.Outgoing, types: []string{"Missing"}, want: 52},
		{name: "dense stops after the next group", g: dense, hub: denseHub, dir: graph.Outgoing, types: []string{"A"}, want: 23},
		{name: "dense last group", g: dense, hub: denseHub, dir: graph.Outgoing, types: []string{"C"}, want: 14},
		{name: "dense absent type reads every group", g: dense, hub: denseHub, dir: graph.Outgoing, types: []string{"D"}, want: 4},
		{name: "dense wrong direction reads groups only", g: dense, hub: denseHub, dir: graph.Incoming, types: []string{"B"}, want: 4},
		{name: "dense untyped", g: dense, hub: denseHub, dir: graph.Either, want: 64},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := slottedAdjacencyReads(test.g, test.hub, test.dir, test.types); got != test.want {
				t.Fatalf("slottedAdjacencyReads = %d, want %d", got, test.want)
			}
		})
	}
}
