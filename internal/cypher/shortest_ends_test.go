package cypher

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// A search between two nodes that an index or an identifier finds only reads
// what is between them.
func TestShortestPathsBetweenKnownNodesReadLittle(t *testing.T) {
	g, engine := ringGraph(t, 5000)
	for _, query := range []string{
		"MATCH p = shortestPath((a:A {id: 5})-[:N*]->(b:A {id: 9})) RETURN length(p)",
		"MATCH p = shortestPath((a:A)-[:N*]->(b:A)) WHERE a.id = 5 AND b.id = 9 RETURN length(p)",
		"MATCH p = shortestPath((a)-[:N*]->(b)) WHERE id(a) = 5 AND id(b) = 9 RETURN length(p)",
		"MATCH p = allShortestPaths((b:A {id: 9})<-[:N*]-(a:A {id: 5})) RETURN length(p)",
		"MATCH p = SHORTEST 1 (a:A {id: 5})-[:N]->+(b:A {id: 9}) RETURN length(p)",
		"MATCH (a:A {id: 5}) MATCH p = shortestPath((a)-[:N*]->(b:A {id: 9})) RETURN length(p)",
	} {
		run(t, g, query) // the first query builds the index
		engine.reads = 0
		if rows := fmt.Sprint(run(t, g, query).Rows); rows != "[[4]]" {
			t.Errorf("%s: %s", query, rows)
		}
		if engine.reads > 100 {
			t.Errorf("%s reads %d elements", query, engine.reads)
		}
	}
}

// A search between two nodes goes from both of them, so that it does not read
// all that is nearer to one of them than the other.
func TestShortestPathsGoFromBothEnds(t *testing.T) {
	// A tree in which the node n has the children 3n-1, 3n and 3n+1.
	engine := &countedReads{InMemoryStorage: graph.NewInMemory()}
	g := graph.NewWithEngine(engine)
	for i := range uint64(29_524) {
		if _, err := g.AddNode([]string{"T"}, graph.Properties{"id": int64(i + 1)}); err != nil {
			t.Fatal(err)
		}
		if i > 0 {
			if _, err := g.AddRel("N", (i+2)/3-1, i, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	catalog := graph.NewIndexCatalog()
	catalog.SetPropertyIndexes([]graph.PropertyIndex{{Name: "ids", EntityType: "NODE", Label: "T", Type: "RANGE", Property: "id"}})
	g.SetIndexCatalog(catalog)
	g.Publish()
	for query, want := range map[string]string{
		"MATCH p = ANY SHORTEST (:T {id: 5})--{2,}(:T {id: 364}) RETURN length(p)":                              "[[7]]",
		"MATCH p = ALL SHORTEST (:T {id: 5}) ((x:T)-[:N]-(y:T))+ (:T {id: 364}) RETURN length(p)":               "[[7]]",
		"MATCH p = SHORTEST 1 GROUP (:T {id: 5})-[:N]-+(:T {id: 364}) RETURN length(p)":                         "[[7]]",
		"MATCH p = ANY SHORTEST (:T {id: 5})-[:N]-+(:T {id: 364} WHERE false) RETURN length(p)":                 "[]",
		"MATCH p = ANY SHORTEST (a:T {id: 5})--{2,}(b:T WHERE b.id = 364) RETURN length(p)":                     "[[7]]",
		"MATCH p = ANY SHORTEST (:T {id: 5}) ((x)-[:N]->(y))+ (:T {id: 364}) RETURN length(p)":                  "[]",
		"MATCH p = shortestPath((a:T {id: 5})-[*]-(b:T {id: 364})) RETURN length(p)":                            "[[7]]",
		"MATCH (a:T {id: 5}), (b:T {id: 364}) MATCH p = ANY SHORTEST (a)--{2,}(b) RETURN length(p)":             "[[7]]",
		"MATCH p = ANY SHORTEST (:T {id: 5}) ((x)-[:N]-(y))+ (:T {id: 6}) RETURN length(p)":                     "[[2]]",
		"MATCH p = ANY SHORTEST (:T {id: 5})-[:N]-{1,6}(:T {id: 364}) RETURN length(p)":                         "[]",
		"MATCH p = ANY SHORTEST (:T {id: 5}) ((x)<-[:N]-(y))* ((u)-[:N]->(v))+ (:T {id: 364}) RETURN length(p)": "[[7]]",
	} {
		run(t, g, query) // the first query builds the index
		engine.reads = 0
		if rows := fmt.Sprint(run(t, g, query).Rows); rows != want {
			t.Errorf("%s: %s, want %s", query, rows, want)
		}
		if engine.reads > 2500 {
			t.Errorf("%s reads %d elements", query, engine.reads)
		}
	}
}

// The results are the same with and without indexes.
func TestEndsOfShortestPathsDoNotChangeResults(t *testing.T) {
	build := func(indexed bool) *graph.Graph {
		g := graph.New()
		random := rand.New(rand.NewPCG(1, 2))
		for i := range 18 {
			if _, err := g.AddNode([]string{[]string{"A", "B"}[i%2]}, graph.Properties{"id": int64(i), "k": int64(i % 3)}); err != nil {
				t.Fatal(err)
			}
		}
		for i := range 14 {
			if _, err := g.AddRel([]string{"N", "M"}[i%2], random.Uint64N(9), random.Uint64N(9), graph.Properties{"w": int64(i)}); err != nil {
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
	result := func(g *graph.Graph, query string) string {
		result, err := Exec(g, mustParseT(t, query))
		if err != nil {
			return err.Error()
		}
		return strings.Join(sortedRows(result), "\n")
	}
	random := rand.New(rand.NewPCG(3, 4))
	pick := func(values ...string) string { return values[random.IntN(len(values))] }
	nodes := []string{"(%s)", "(%s:A)", "(%s:A {id: 4})", "(%s:B {k: 1})", "(%s:A {id: 2})", "(%s:A WHERE %[1]s.id = 6)"}
	found := 0
	for range 1500 {
		start, end := fmt.Sprintf(pick(nodes...), "a"), fmt.Sprintf(pick(nodes...), "b")
		var pattern string
		if random.IntN(2) == 0 {
			relationship := pick("-[r:N*]->", "<-[r*..4]-", "-[r*0..]-", "-[r:M*0..2]->", "-[r]->", "<-[r:M|N*]-")
			pattern = pick("allShortestPaths(", "allShortestPaths(", "shortestPath(") + start + relationship + end + ")"
		} else {
			relationship := pick("-[r:N]->+", "<-[r]-+", "-[r]-*", "-[r:M]->{0,2}", "-[r:N]->{2,5}")
			pattern = pick("ALL SHORTEST ", "SHORTEST 2 GROUPS ", "ANY SHORTEST ", "SHORTEST 1 ", "SHORTEST 3 ") + start + relationship + end
		}
		query := pick("MATCH p = ", "MATCH (b:A {id: 4}) MATCH p = ", "MATCH (z:B {id: 3}) OPTIONAL MATCH p = ", "UNWIND [2, 4] AS i MATCH (a:A {id: i}) MATCH p = ") +
			pattern + pick("", "", " WHERE b.id = 4", " WHERE id(b) = 5", " WHERE a <> b", " WHERE a <> b AND b.k = 1", " WHERE id(b) IN [1, 2]", " WHERE length(p) > 1 AND id(b) = 7") +
			" RETURN id(a), id(b), length(p)"
		want, got := result(plain, query), result(indexed, query)
		if got != want {
			t.Fatalf("%s returns with indexes:\n%s\nand without:\n%s", query, got, want)
		}
		if want != "" && !strings.Contains(want, "same") {
			found++
		}
	}
	if found < 500 {
		t.Errorf("only %d queries have results", found)
	}
}

func TestPlansOfShortestPathsFindBothEnds(t *testing.T) {
	g, _ := ringGraph(t, 5000)
	plan := planBelowResults(t, g, "MATCH p = shortestPath((a:A {id: 5})-[:N*]->(b:A {id: 9})) RETURN p")
	if !strings.HasPrefix(plan, "StatefulShortestPath(Into)") {
		t.Errorf("plan %s", plan)
	}
}
