package cypher

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// countedReads counts the elements and the identifiers that a query gets.
type countedReads struct {
	*graph.InMemoryStorage
	reads int
}

func (e *countedReads) GetNode(id uint64) *graph.Node {
	e.reads++
	return e.InMemoryStorage.GetNode(id)
}

func (e *countedReads) GetRel(id uint64) *graph.Relationship {
	e.reads++
	return e.InMemoryStorage.GetRel(id)
}

func counted[T any](e *countedReads, elements []T) []T {
	e.reads += len(elements)
	return elements
}

func (e *countedReads) Nodes() []*graph.Node        { return counted(e, e.InMemoryStorage.Nodes()) }
func (e *countedReads) Rels() []*graph.Relationship { return counted(e, e.InMemoryStorage.Rels()) }
func (e *countedReads) AllNodeIDs() []uint64        { return counted(e, e.InMemoryStorage.AllNodeIDs()) }
func (e *countedReads) AllRelIDs() []uint64         { return counted(e, e.InMemoryStorage.AllRelIDs()) }
func (e *countedReads) ScanNodesByLabel(l string) []uint64 {
	return counted(e, e.InMemoryStorage.ScanNodesByLabel(l))
}
func (e *countedReads) ScanRelsByType(t string) []uint64 {
	return counted(e, e.InMemoryStorage.ScanRelsByType(t))
}

// ringGraph has a ring of nodes with a label for each tenth of them, an index
// on nodes and one on relationships.
func ringGraph(t *testing.T, size int) (*graph.Graph, *countedReads) {
	t.Helper()
	engine := &countedReads{InMemoryStorage: graph.NewInMemory()}
	g := graph.NewWithEngine(engine)
	for i := range size {
		labels := []string{"A"}
		if i%10 == 0 {
			labels = append(labels, "B")
		}
		if _, err := g.AddNode(labels, graph.Properties{"id": int64(i), "group": int64(i % 7)}); err != nil {
			t.Fatal(err)
		}
	}
	for i := range size {
		if _, err := g.AddRel("N", uint64(i), uint64((i+1)%size), graph.Properties{"w": int64(i)}); err != nil {
			t.Fatal(err)
		}
	}
	catalog := graph.NewIndexCatalog()
	catalog.SetPropertyIndexes([]graph.PropertyIndex{
		{Name: "ids", EntityType: "NODE", Label: "A", Type: "RANGE", Property: "id"},
		{Name: "pairs", EntityType: "NODE", Label: "A", Type: "RANGE", Properties: []string{"group", "id"}},
		{Name: "weights", EntityType: "RELATIONSHIP", RelationshipType: "N", Type: "RANGE", Property: "w"},
	})
	g.SetIndexCatalog(catalog)
	g.Publish()
	return g, engine
}

func TestLookupsDoNotReadTheWholeGraph(t *testing.T) {
	small, smallEngine := ringGraph(t, 50)
	large, largeEngine := ringGraph(t, 5000)
	for _, query := range []string{
		"EXPLAIN MATCH (a:A) RETURN a",
		"EXPLAIN MATCH (a:A&B) RETURN a",
		"EXPLAIN MATCH (a:A)-[:N]->(b:B) RETURN a, b",
		"EXPLAIN MATCH (a:A)-[:N]-(b:B) RETURN a, b",
		"EXPLAIN MATCH (a:A)-[:N]->(b)-[:N]->(c:B) RETURN a, b, c",
		"EXPLAIN MATCH (a:A) MATCH (a)-[:N]->(b:B) RETURN a, b",
		"EXPLAIN MATCH (a:A) MATCH (b:B) MATCH (a)-[:N]->(b) RETURN a, b",
		"EXPLAIN MATCH (a:A)-[:N*1..3]->(b:B) RETURN a, b",
		"EXPLAIN MATCH (a:A)((x)-[:N]->(y)){1,3}(b:B) RETURN a, b",
		"EXPLAIN MATCH ()-[r:N]->() RETURN r",
		"EXPLAIN MATCH ()-[r:N]-() RETURN r",
		"EXPLAIN MATCH (a:A) OPTIONAL MATCH (a)-[:N]->(b:B) RETURN a, b",
		"EXPLAIN MATCH (a:A) WHERE a.id > 10 RETURN a",
		"EXPLAIN MATCH (a:A) WHERE a.id IN [1, 2, 3] RETURN a",
		"EXPLAIN MATCH (a:A) WHERE a.group = 1 AND a.id > 10 RETURN a",
		"EXPLAIN MATCH ()-[r:N]->() WHERE r.w > 10 RETURN r",
		"EXPLAIN MATCH ()-[r:N]->() WHERE r.w IN [1, 2] RETURN r",
		"MATCH (a:A {id: 5}) RETURN a.id",
		"MATCH (a:A) WHERE a.id IN [1, 2, 3] RETURN a.id",
		"MATCH (a:A {id: 5})-[:N]->(b) RETURN b.id",
		"MATCH (a:A {id: 5})<-[:N]-(b) RETURN b.id",
		"MATCH (a:A {id: 5})-[:N]-(b:A) RETURN b.id",
		"MATCH (a:A {id: 5}) MATCH (a)-[:N]->(b:A) RETURN b.id",
		"MATCH (a:A {id: 5})-[:N*1..3]->(b) RETURN b.id",
		"MATCH (a:A {id: 5}), (b:A {id: 7}) RETURN a.id, b.id",
	} {
		reads := func(g *graph.Graph, engine *countedReads) (int, string) {
			run(t, g, query) // reads the statistics
			engine.reads = 0
			result := run(t, g, query)
			return engine.reads, fmt.Sprint(result.Rows)
		}
		few, _ := reads(small, smallEngine)
		many, _ := reads(large, largeEngine)
		if many > few+200 {
			t.Errorf("%s reads %d elements of the large graph and %d of the small one", query, many, few)
		}
	}
}
