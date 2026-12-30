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
				{Name: "n", EntityType: "RELATIONSHIP", RelationshipType: "N", Type: "RANGE", Property: "w"},
				{Name: "m", EntityType: "RELATIONSHIP", RelationshipType: "M", Type: "RANGE", Property: "w"},
			})
			g.SetIndexCatalog(catalog)
		}
		return g
	}
	plain, indexed := build(false), build(true)
	nodes := []string{"()", "(%s)", "(%s:A)", "(%s:A {id: 4})", "(%s:B {k: 1})", "(%s:A {id: 2})"}
	relationships := []string{"-[%s:N {w: 6}]->", "<-[%s:M {w: 7}]-", "-[%s:N]->", "<-[%s:N]-", "-[%s]-", "-[%s:M|N]->", "-[%s:N*1..2]->", "<-[%s*0..2]-"}
	random := rand.New(rand.NewPCG(3, 4))
	name := func(pattern, variable string) string { return strings.ReplaceAll(pattern, "%s", variable) }
	for range 3000 {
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
		prefix := []string{"MATCH ", "MATCH p = ", "MATCH (b:A {id: 4}) MATCH p = ", "MATCH (z:B) OPTIONAL MATCH p = ", "UNWIND [2, 4] AS i MATCH (a:A {id: i}) MATCH p = "}[random.IntN(5)]
		if strings.HasPrefix(prefix, "UNWIND") && strings.Contains(text, "(b") {
			text = strings.ReplaceAll(text, "{k: 1}", "{k: i - 2}")
			text += []string{"", " WHERE b.k = i - 2", " WHERE b.id = i", " WHERE b.k IN [i - 3, 0]", " WHERE b.k >= i - 3 AND b.id > i"}[random.IntN(5)]
		}
		if prefix == "MATCH " {
			returned = append(returned[2:], "id(a) AS a")
		}
		query := prefix + text + " RETURN " + strings.Join(returned, ", ")
		if random.IntN(3) == 0 {
			query = "CALL () { " + query + " } RETURN *"
		} else if clauses, correlated := strings.CutPrefix(query, "UNWIND [2, 4] AS i "); correlated {
			query = "UNWIND [2, 4] AS i CALL (i) { " + clauses + " } RETURN *"
		}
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

// An identifier gives the element without a scan, also when a function or an
// earlier clause returns it.
func TestIdentifiersFindElementsWithoutAScan(t *testing.T) {
	g, engine := ringGraph(t, 5000)
	params := Params{"id": int64(5), "text": "5", "texts": []any{"5", "7", "99999", nil, "x", "5"}}
	for query, want := range map[string]string{
		"MATCH (a) WHERE id(a) = 5 RETURN a.id":                                                            "[[5]]",
		"MATCH (a) WHERE 5 = id(a) RETURN a.id":                                                            "[[5]]",
		"MATCH (a) WHERE id(a) = 5.0 RETURN a.id":                                                          "[[5]]",
		"MATCH (a) WHERE id(a) = -5 RETURN a.id":                                                           "[]",
		"MATCH (a) WHERE id(a) = '5' RETURN a.id":                                                          "[]",
		"MATCH (a) WHERE id(a) = null RETURN a.id":                                                         "[]",
		"MATCH (a:B) WHERE id(a) = 5 RETURN a.id":                                                          "[]",
		"MATCH (a:A) WHERE id(a) = 5 AND a.id > 5 RETURN a.id":                                             "[]",
		"MATCH (a:A) WHERE id(a) = toInteger($text) RETURN a.id":                                           "[[5]]",
		"MATCH (a WHERE elementId(a) = $text) RETURN a.id":                                                 "[[5]]",
		"MATCH (a) WHERE elementId(a) IN $texts RETURN a.id":                                               "[[5] [7]]",
		"MATCH (a) WHERE elementId(a) = 'gql1:bm8:5' RETURN a.id":                                          "[]",
		"MATCH (a) WHERE id(a) = 5 OR id(a) IN [9, 7] RETURN a.id":                                         "[[5] [7] [9]]",
		"MATCH (a), (b) WHERE elementId(a) = $text AND elementId(b) = '6' RETURN a.id, b.id":               "[[5 6]]",
		"UNWIND ['5', '6'] AS i MATCH (a) WHERE elementId(a) = i RETURN a.id":                              "[[5] [6]]",
		"MATCH (a) WHERE id(a) = $id MATCH (b) WHERE id(b) = a.id + 1 RETURN b.id":                         "[[6]]",
		"MATCH (a)-[:N]->(b) WHERE elementId(b) = $text RETURN a.id":                                       "[[4]]",
		"MATCH (a)-[:N]->(b)-[:N]->(c) WHERE id(b) = 5 RETURN a.id, c.id":                                  "[[4 6]]",
		"MATCH (a)-[r]->(b) WHERE id(a) = 5 AND id(b) = 6 RETURN id(r)":                                    "[[5]]",
		"MATCH (a)-[r:N]->(b) WHERE elementId(r) = $text RETURN a.id, b.id":                                "[[5 6]]",
		"MATCH (a)<-[r:N]-(b) WHERE elementId(r) = $text RETURN a.id, b.id":                                "[[6 5]]",
		"MATCH (a)-[r:N]-(b) WHERE elementId(r) = $text RETURN a.id, b.id":                                 "[[5 6] [6 5]]",
		"MATCH (a)-[r:M]->(b) WHERE id(r) = 5 RETURN a.id":                                                 "[]",
		"MATCH (:B)-[r]->() WHERE id(r) = 5 RETURN 1":                                                      "[]",
		"MATCH p = ()-[r]->() WHERE id(r) IN [5, 8] RETURN [n IN nodes(p) | n.id]":                         "[[[5 6]] [[8 9]]]",
		"MATCH (a)-[r WHERE id(r) = 5]->(b) RETURN a.id":                                                   "[[5]]",
		"MATCH (a:A) WHERE id(a) IN [5, 9, 7] AND a.id > 5 RETURN a.id ORDER BY a.id DESC":                 "[[9] [7]]",
		"MATCH (a:A) WHERE id(a) IN [5, 9, 7] AND a.group >= 0 RETURN a.id ORDER BY a.group":               "[[7] [9] [5]]",
		"MATCH (a:A) WHERE id(a) IN [5, 9, 7] AND a.group >= 0 RETURN a.id ORDER BY a.group, a.id LIMIT 2": "[[7] [9]]",
		"MATCH (a:A) WHERE id(a) IN [5, 9, 7] RETURN max(a.id), min(a.group)":                              "[[9 0]]",
		"MATCH ()-[r:N]->() WHERE id(r) IN [5, 9, 7] AND r.w > 5 RETURN r.w ORDER BY r.w DESC":             "[[9] [7]]",
		"MATCH ()-[r:N]->() WHERE id(r) IN [5, 9, 7] AND r.w > 5 RETURN r.w ORDER BY r.w DESC LIMIT 1":     "[[9]]",
		"OPTIONAL MATCH (a) WHERE id(a) = 5 RETURN a.id":                                                   "[[5]]",
		"OPTIONAL MATCH (a) WHERE id(a) = 99999 RETURN a.id":                                               "[[<nil>]]",
		"MATCH (a) WHERE id(a) = 5 OPTIONAL MATCH (a)-[r]->(b) WHERE id(r) = 6 RETURN a.id, b.id":          "[[5 <nil>]]",
	} {
		runP(t, g, query, params)
		engine.reads = 0
		if got := fmt.Sprint(runP(t, g, query, params).Rows); got != want {
			t.Errorf("%s = %s, want %s", query, got, want)
		}
		if engine.reads > 200 {
			t.Errorf("%s reads %d elements", query, engine.reads)
		}
	}
}

// The clauses of a subquery use the same indexes as the ones outside of it.
func TestSubqueriesDoNotReadTheWholeGraph(t *testing.T) {
	g, engine := ringGraph(t, 5000)
	params := Params{"id": int64(5)}
	for query, want := range map[string]string{
		"CALL () { MATCH (a:A) WHERE a.id = 5 RETURN a.id AS v } RETURN v":                                                                             "[[5]]",
		"CALL { MATCH (a:A) WHERE a.id IN [5, 7] RETURN a.id AS v } RETURN v":                                                                          "[[5] [7]]",
		"CALL { MATCH (a:A) WHERE a.id > 4997 RETURN a.id AS v ORDER BY v DESC LIMIT 1 } RETURN v":                                                     "[[4999]]",
		"CALL { MATCH (a:A) WHERE a.id = $id RETURN a.id AS v UNION MATCH (a:A) WHERE a.id = 6 RETURN a.id AS v } RETURN v":                            "[[5] [6]]",
		"UNWIND [5, 6] AS i CALL (i) { MATCH (a:A) WHERE id(a) = i RETURN a.id AS v } RETURN i, v":                                                     "[[5 5] [6 6]]",
		"UNWIND [5, 6] AS i CALL (i) { MATCH (a:A {id: i}) MATCH (b)-[:N]->(a) RETURN b.id AS v } RETURN i, v":                                         "[[5 4] [6 5]]",
		"UNWIND [5, 6] AS i CALL { WITH i MATCH (b)-[:N]->(a:A {id: i}) RETURN b.id AS v } RETURN i, v":                                                "[[5 4] [6 5]]",
		"MATCH (a:A {id: 5}) CALL (a) { MATCH (b)-[:N]->(a) RETURN b.id AS v } RETURN v":                                                               "[[4]]",
		"MATCH (a:A {id: 5}) CALL (*) { MATCH (b)-[:N]->(a) RETURN b.id AS v } RETURN v":                                                               "[[4]]",
		"MATCH (a:A {id: 5}) CALL (a) { CALL (a) { MATCH (b) WHERE id(b) = a.id RETURN b.id AS w } RETURN w AS v } RETURN v":                           "[[5]]",
		"MATCH (a:A {id: 5}) RETURN COUNT { MATCH (b) WHERE id(b) = a.id + 1 }":                                                                        "[[1]]",
		"MATCH (a:A {id: 5}) RETURN EXISTS { MATCH (b:A) WHERE b.id = 6 }":                                                                             "[[true]]",
		"MATCH (a:A {id: 5}) RETURN EXISTS { (b)-[:N]->(a) }":                                                                                          "[[true]]",
		"MATCH (a:A {id: 5}) RETURN COLLECT { MATCH (b)-[:N]->(a) RETURN b.id }":                                                                       "[[[4]]]",
		"MATCH (a:A {id: 5}) WHERE COUNT { (b)-->(a) } = 1 RETURN a.id":                                                                                "[[5]]",
		"MATCH (a:A {id: 5}) RETURN a.id AS v UNION MATCH (b)-[:N]->(a:A {id: 5}) RETURN b.id AS v":                                                    "[[5] [4]]",
		"CYPHER 25 MATCH (a:A {id: 5}) RETURN a NEXT MATCH (b)-[:N]->(a) RETURN b.id AS v":                                                             "[[4]]",
		"CYPHER 25 UNWIND [5, 6] AS i CALL (i) { WHEN i = 5 THEN { MATCH (b)-[:N]->(a:A {id: i}) RETURN b.id AS v } ELSE { RETURN 0 AS v } } RETURN v": "[[4] [0]]",
		"UNWIND [5, 6] AS i CALL (i) { MATCH (b)-[:N]->(a:A {id: i}) RETURN b.id AS v } IN TRANSACTIONS RETURN v":                                      "[[4] [5]]",
		"OPTIONAL CALL () { MATCH (a:A) WHERE a.id = -1 RETURN a.id AS v } RETURN v":                                                                   "[[<nil>]]",
	} {
		runP(t, g, query, params)
		engine.reads = 0
		if got := fmt.Sprint(runP(t, g, query, params).Rows); got != want {
			t.Errorf("%s = %s, want %s", query, got, want)
		}
		if engine.reads > 200 {
			t.Errorf("%s reads %d elements", query, engine.reads)
		}
	}
}

// A value of an earlier clause finds nodes in an index like a constant.
func TestValuesOfEarlierClausesSeekInIndexes(t *testing.T) {
	g, engine := ringGraph(t, 1500)
	params := Params{"rows": []any{map[string]any{"id": int64(5)}, map[string]any{"id": int64(6)}, map[string]any{}}}
	for query, want := range map[string]string{
		"UNWIND $rows AS row MATCH (a:A) WHERE a.id = row.id RETURN a.id":                                    "[[5] [6]]",
		"UNWIND $rows AS row MATCH (a:A {id: row.id}) RETURN a.id":                                           "[[5] [6]]",
		"UNWIND [5, 6] AS i MATCH (a:A) WHERE i = a.id RETURN a.id":                                          "[[5] [6]]",
		"UNWIND [5, 6] AS i MATCH (a:A) WHERE a.id = i + 1 RETURN a.id":                                      "[[6] [7]]",
		"UNWIND [5, 6] AS i MATCH (a:A) WHERE a.id IN [i, 9] RETURN a.id":                                    "[[5] [9] [6] [9]]",
		"UNWIND [5, 6] AS i MATCH (a:A) WHERE a.id = i OR a.id = 9 RETURN a.id":                              "[[5] [9] [6] [9]]",
		"WITH [5, 6] AS ids MATCH (a:A) WHERE a.id IN ids RETURN a.id":                                       "[[5] [6]]",
		"UNWIND [1496, 1497] AS i MATCH (a:A) WHERE a.id > i RETURN a.id":                                    "[[1497] [1498] [1499] [1498] [1499]]",
		"UNWIND [1496, 1497] AS i MATCH (a:A) WHERE a.id > i RETURN a.id ORDER BY a.id LIMIT 3":              "[[1497] [1498] [1498]]",
		"UNWIND [1497, 1496] AS i MATCH (a:A) WHERE a.id > i RETURN a.id ORDER BY a.id DESC":                 "[[1499] [1499] [1498] [1498] [1497]]",
		"MATCH (a:A {id: 5}) MATCH (b:A) WHERE b.id = a.id + 1 RETURN b.id":                                  "[[6]]",
		"UNWIND $rows AS row MATCH (a:A)-[:N]->(b) WHERE a.id = row.id RETURN b.id":                          "[[6] [7]]",
		"UNWIND $rows AS row MATCH (b)-[:N]->(a:A) WHERE a.id = row.id RETURN b.id":                          "[[4] [5]]",
		"UNWIND $rows AS row MATCH (a:A), (b:A) WHERE a.id = row.id AND b.id = row.id + 1 RETURN a.id, b.id": "[[5 6] [6 7]]",
		"UNWIND [5, 6] AS i CALL (i) { MATCH (a:A) WHERE a.id = i RETURN a.id AS v } RETURN v":               "[[5] [6]]",
		"UNWIND [5, 6] AS i OPTIONAL MATCH (a:A {id: i}) WHERE a.id > 5 RETURN a.id":                         "[[<nil>] [6]]",
		"UNWIND [5, -6] AS i OPTIONAL MATCH (a:A) WHERE a.id = i RETURN a.id":                                "[[5] [<nil>]]",
	} {
		runP(t, g, query, params)
		engine.reads = 0
		if got := fmt.Sprint(runP(t, g, query, params).Rows); got != want {
			t.Errorf("%s = %s, want %s", query, got, want)
		}
		if engine.reads > 100 {
			t.Errorf("%s reads %d elements", query, engine.reads)
		}
	}
}

// A match reads only the relationships that their index finds.
func TestMatchesReadRelationshipsFromTheirIndex(t *testing.T) {
	g, engine := ringGraph(t, 5000)
	params := Params{"w": int64(5), "rows": []any{map[string]any{"w": int64(5)}, map[string]any{}}}
	for query, want := range map[string]string{
		"MATCH (a)-[r:N {w: 5}]->(b) RETURN a.id, b.id":                                                "[[5 6]]",
		"MATCH (a)<-[r:N {w: $w}]-(b) RETURN a.id, b.id":                                               "[[6 5]]",
		"MATCH (a)-[r:N {w: 5}]-(b) RETURN a.id, b.id":                                                 "[[5 6] [6 5]]",
		"MATCH (a)-[:N {w: 5}]->(b) RETURN a.id, b.id":                                                 "[[5 6]]",
		"MATCH ()-[r:N]->() WHERE r.w = 5 RETURN r.w":                                                  "[[5]]",
		"MATCH ()-[r:N]->() WHERE r.w IN [5, 7, null, 5] RETURN r.w":                                   "[[5] [7]]",
		"MATCH ()-[r:N]->() WHERE r.w = 5 OR r.w = 7 RETURN r.w":                                       "[[5] [7]]",
		"MATCH ()-[r:N]->() WHERE r.w = null RETURN r.w":                                               "[]",
		"MATCH ()-[r:N {w: null}]->() RETURN r.w":                                                      "[]",
		"MATCH (a:A)-[r:N]->(b:B) WHERE r.w = 9 RETURN a.id, b.id":                                     "[[9 10]]",
		"MATCH (a:B)-[r:N]->(b:B) WHERE r.w = 9 RETURN a.id, b.id":                                     "[]",
		"MATCH (a:A)-[r:N]->(b {id: 6}) WHERE r.w = 5 RETURN a.id":                                     "[[5]]",
		"MATCH p = ()-[r:N {w: 5}]->() RETURN [n IN nodes(p) | n.id]":                                  "[[[5 6]]]",
		"UNWIND [5, 7] AS i MATCH ()-[r:N]->() WHERE r.w = i RETURN r.w":                               "[[5] [7]]",
		"UNWIND $rows AS row MATCH ()-[r:N {w: row.w}]->() RETURN r.w":                                 "[[5]]",
		"UNWIND [4997, 4998] AS i MATCH ()-[r:N]->() WHERE r.w > i RETURN r.w":                         "[[4998] [4999] [4999]]",
		"MATCH ()-[r:N]->() WHERE r.w > 4997 RETURN r.w ORDER BY r.w DESC":                             "[[4999] [4998]]",
		"OPTIONAL MATCH ()-[r:N {w: -1}]->() RETURN r.w":                                               "[[<nil>]]",
		"MATCH (a:A {id: 5}) MATCH ()-[r:N]->(b) WHERE r.w = a.id + 1 RETURN b.id":                     "[[7]]",
		"MATCH (a:A {group: 5})-[r:N {w: 5}]->(b) RETURN a.id":                                         "[[5]]",
		"MATCH (a:A {id: 5})-[r:N {w: 5}]->(b) RETURN a.id":                                            "[[5]]",
		"MATCH (a)-[r:N {w: 5}]->(b)-[:N]->(c) RETURN a.id, b.id, c.id":                                "[[5 6 7]]",
		"MATCH (a)-[:N]->(b)-[r:N]->(c)-[:N]->(d) WHERE r.w = 5 RETURN a.id, b.id, c.id, d.id":         "[[4 5 6 7]]",
		"MATCH (a)-[q]->(b)-[r]->(c) WHERE id(r) = 5 RETURN a.id, id(q), c.id":                         "[[4 4 6]]",
		"MATCH (a)-[q]-(b)-[r]-(c) WHERE id(r) = 5 RETURN a.id, b.id, c.id ORDER BY a.id":              "[[4 5 6] [7 6 5]]",
		"MATCH (a)-[q*1..2]->(b)-[r]->(c) WHERE id(r) = 5 RETURN a.id, [x IN q | id(x)] ORDER BY a.id": "[[3 [3 4]] [4 [4]]]",
		"MATCH ()-[r:N {w: 5}]->(), ()-[q:N {w: 6}]->() RETURN r.w, q.w":                               "[[5 6]]",
		"MATCH ()-[r:N {w: 5}]->(), ()-[q:N {w: 5}]->() RETURN r.w, q.w":                               "[]",
	} {
		engine.reads = 0
		if got := fmt.Sprint(runP(t, g, query, params).Rows); got != want {
			t.Errorf("%s = %s, want %s", query, got, want)
		}
		if engine.reads > 200 {
			t.Errorf("%s reads %d elements", query, engine.reads)
		}
	}
}
