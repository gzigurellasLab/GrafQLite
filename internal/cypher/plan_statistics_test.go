package cypher

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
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

func TestMatchesStartAtTheSelectiveEnd(t *testing.T) {
	g, engine := ringGraph(t, 5000)
	for query, want := range map[string]string{
		"MATCH (b)<-[:N]-(a:A {id: 5}) RETURN b.id":                                                  "[[6]]",
		"MATCH (b)-[:N]->(a:A {id: 5}) RETURN b.id":                                                  "[[4]]",
		"MATCH (b)-[:N]->(a:A) WHERE a.id = 5 RETURN b.id":                                           "[[4]]",
		"MATCH (b:A)-[:N]->(a:A) WHERE a.id IN [5, 6] RETURN b.id ORDER BY b.id":                     "[[4] [5]]",
		"MATCH (c)-[:N]->(b)-[:N]->(a:A {id: 5}) RETURN c.id, b.id":                                  "[[3 4]]",
		"MATCH (b)-[r:N]->(a:A {id: 5}) RETURN r.w, startNode(r).id, b.id":                           "[[4 4 4]]",
		"MATCH (a:A {id: 5}) MATCH (b)<-[:N]-(a) RETURN b.id":                                        "[[6]]",
		"MATCH (a:A {id: 5}) MATCH (c)-[:N]->(b)-[:N]->(a) RETURN c.id":                              "[[3]]",
		"MATCH (a:A {id: 5}), (b)-[:N]->(a) RETURN b.id":                                             "[[4]]",
		"MATCH (a:A {id: 5}) OPTIONAL MATCH (b:B)-[:N]->(a) RETURN b.id":                             "[[<nil>]]",
		"UNWIND [5, 9] AS id MATCH (b)-[:N]->(a:A {id: id}) RETURN b.id":                             "[[4] [8]]",
		"MATCH p = (b)-[:N]->(a:A {id: 5}) RETURN [n IN nodes(p) | n.id]":                            "[[[4 5]]]",
		"MATCH p = (b)-[:N*2]->(a:A {id: 5}) RETURN [n IN nodes(p) | n.id]":                          "[[[3 4 5]]]",
		"MATCH (b)-[r:N*2]->(a:A {id: 5}) RETURN [x IN r | x.w]":                                     "[[[3 4]]]",
		"MATCH p = (c)-[r:N*2]->(b)-[:N]->(a:A {id: 5}) RETURN [x IN r | x.w], [n IN nodes(p)|n.id]": "[[[2 3] [2 3 4 5]]]",
		"MATCH (c)-[:N]->(a:A {id: 5})-[:N]->(b) RETURN c.id, b.id":                                  "[[4 6]]",
		"MATCH (d)-[:N]->(c)-[:N]->(a:A {id: 5})-[:N]->(b) RETURN d.id, c.id, b.id":                  "[[3 4 6]]",
		"MATCH p = (c)-[:N]->(a:A {id: 5})-[:N]->(b) RETURN [n IN nodes(p) | n.id]":                  "[[[4 5 6]]]",
		"MATCH (c)-[:N]-(a:A {id: 5})-[:N]-(b) RETURN c.id, b.id ORDER BY c.id":                      "[[4 6] [6 4]]",
	} {
		run(t, g, query)
		engine.reads = 0
		if got := fmt.Sprint(run(t, g, query).Rows); got != want {
			t.Errorf("%s returns %s, want %s", query, got, want)
		}
		if engine.reads > 200 {
			t.Errorf("%s reads %d elements", query, engine.reads)
		}
	}
}

// Each query has the same rows with indexes, where a match can start at another
// node, and without them.
func TestStartNodesDoNotChangeResults(t *testing.T) {
	build := func(indexed bool) *graph.Graph {
		g := graph.New()
		random := rand.New(rand.NewPCG(1, 2))
		for i := range 12 {
			if _, err := g.AddNode([]string{[]string{"A", "B"}[i%2]}, graph.Properties{"id": int64(i), "k": int64(i % 3)}); err != nil {
				t.Fatal(err)
			}
		}
		for i := range 30 {
			if _, err := g.AddRel([]string{"N", "M"}[i%2], random.Uint64N(12), random.Uint64N(12), graph.Properties{"w": int64(i)}); err != nil {
				t.Fatal(err)
			}
		}
		if indexed {
			catalog := graph.NewIndexCatalog()
			catalog.SetPropertyIndexes([]graph.PropertyIndex{
				{Name: "a", EntityType: "NODE", Label: "A", Type: "RANGE", Property: "id"},
				{Name: "b", EntityType: "NODE", Label: "B", Type: "RANGE", Property: "k"},
			})
			g.SetIndexCatalog(catalog)
		}
		return g
	}
	plain, indexed := build(false), build(true)
	nodes := []string{"()", "(%s)", "(%s:A)", "(%s:A {id: 4})", "(%s:B {k: 1})", "(%s:A {id: 2})"}
	relationships := []string{"-[%s:N]->", "<-[%s:N]-", "-[%s]-", "-[%s:M|N]->", "-[%s:N*1..2]->", "<-[%s*0..2]-"}
	random := rand.New(rand.NewPCG(3, 4))
	name := func(pattern, variable string) string { return strings.ReplaceAll(pattern, "%s", variable) }
	for range 1500 {
		var pattern strings.Builder
		pattern.WriteString(name(nodes[random.IntN(len(nodes))], "a"))
		returned := []string{"[x IN nodes(p) | id(x)] AS nodes", "[x IN relationships(p) | id(x)] AS relationships"}
		for i := range 1 + random.IntN(3) {
			relationship := relationships[random.IntN(len(relationships))]
			variable := fmt.Sprintf("r%d", i)
			pattern.WriteString(name(relationship, variable))
			if strings.Contains(relationship, "*") {
				returned = append(returned, fmt.Sprintf("[x IN %s | id(x)] AS %s", variable, variable))
			} else {
				returned = append(returned, fmt.Sprintf("id(%s) AS %s", variable, variable))
			}
			node := name(nodes[random.IntN(len(nodes))], string(rune('b'+i)))
			if random.IntN(8) == 0 {
				node = "(a)"
			}
			pattern.WriteString(node)
		}
		text := pattern.String()
		if strings.HasPrefix(text, "()") {
			text = "(a" + text[1:]
		}
		prefix := []string{"MATCH p = ", "MATCH (b:A {id: 4}) MATCH p = ", "MATCH (z:B) OPTIONAL MATCH p = ", "UNWIND [2, 4] AS i MATCH (a:A {id: i}) MATCH p = "}[random.IntN(4)]
		query := prefix + text + " RETURN " + strings.Join(returned, ", ")
		if want, got := sortedRows(run(t, plain, query)), sortedRows(run(t, indexed, query)); !slices.Equal(want, got) {
			t.Fatalf("%s\nreturns %d rows with indexes and %d without them:\n%v\n%v", query, len(got), len(want), got, want)
		}
	}
}

func sortedRows(result *Result) []string {
	rows := make([]string, len(result.Rows))
	for i, values := range result.Rows {
		rows[i] = fmt.Sprint(values...)
	}
	slices.Sort(rows)
	return rows
}
