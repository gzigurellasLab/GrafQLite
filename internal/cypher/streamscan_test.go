package cypher

import (
	"reflect"
	"sort"
	"testing"

	"github.com/gzigurella/GrafQLite/internal/graph"
)

// buildDenseEdges builds a small dense graph and returns it plus the node IDs. Edges:
//
//	0: A -E-> B
//	1: A -E-> C
//	2: B -E-> C
//	3: C -X-> A
func buildDenseEdges(t *testing.T) (*graph.Graph, uint64, uint64, uint64) {
	t.Helper()
	d := graph.NewDense()
	a, eA := d.AddNode([]string{"A"}, nil)
	b, eB := d.AddNode([]string{"B"}, nil)
	c, eC := d.AddNode([]string{"C"}, nil)
	if eA != nil || eB != nil || eC != nil {
		t.Fatalf("AddNode: %v / %v / %v", eA, eB, eC)
	}
	d.AddEdge("E", a, b)
	d.AddEdge("E", a, c)
	d.AddEdge("E", b, c)
	d.AddEdge("X", c, a)
	d.BuildCSR() // finalize buffered edges into CSR so they are traversable
	return graph.NewWithEngine(d), a, b, c
}

func eqInt(t *testing.T, col []any, want int64, msg string) {
	t.Helper()
	if len(col) != 1 || !reflect.DeepEqual(col[0], want) {
		t.Fatalf("%s: got %v, want [%d]", msg, col, want)
	}
}

// TestStreamScanPlainCountFastPath verifies plain counts over a dense full-scan take the allocation-free CSR fast path and return
// correct totals, with and without a single-type filter.
func TestStreamScanPlainCountFastPath(t *testing.T) {
	g, _, _, _ := buildDenseEdges(t)
	res := run(t, g, `MATCH ()-[r:E]->() RETURN count(r) AS c`)
	eqInt(t, col(res, 0), 3, "count(r)")
	res = run(t, g, `MATCH ()-[r]->() RETURN count(*) AS c`)
	eqInt(t, col(res, 0), 4, "count(*)")
}

// TestStreamScanConstrainedFallsBack verifies that an end-node constraint routes to the generic per-edge path (fresh Relationship +
// nodeMatches on the endpoint) and filters correctly.
func TestStreamScanConstrainedFallsBack(t *testing.T) {
	g, _, bID, _ := buildDenseEdges(t)
	_ = bID
	res := run(t, g, `MATCH ()-[r:E]->(x:B) RETURN count(r) AS c`)
	eqInt(t, col(res, 0), 1, "constrained count(r)") // only A -E-> B ends at a :B node
}

// TestStreamScanCollectNoAliasing verifies that a value-retaining aggregate (collect) is not corrupted by Relationship-object reuse:
// the three E edges must come back as distinct IDs {0,1,2}, not three copies of one edge.
func TestStreamScanCollectNoAliasing(t *testing.T) {
	g, _, _, _ := buildDenseEdges(t)
	res := run(t, g, `MATCH ()-[r:E]->() RETURN collect(r) AS rs`)
	raw, ok := col(res, 0)[0].([]any)
	if !ok {
		t.Fatalf("collect(r) is not a list: %T", col(res, 0)[0])
	}
	ids := make([]int64, len(raw))
	for i, el := range raw {
		m, okM := el.(map[string]any)
		id, okID := m["id"].(int64)
		if !okM || !okID {
			t.Fatalf("collected element %d is not a rendered relationship: %#v", i, el)
		}
		ids[i] = id
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	if !reflect.DeepEqual(ids, []int64{0, 1, 2}) {
		t.Fatalf("collect(r) IDs: %v, want [0 1 2]", ids)
	}
}
