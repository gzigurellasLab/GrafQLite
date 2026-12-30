package cypher

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// namedGraph has nodes A and relationships N with names, as texts and, for a
// few, as numbers. The indexes are of the given type.
func namedGraph(t *testing.T, size int, indexTypes ...string) (*graph.Graph, *countedReads) {
	t.Helper()
	engine := &countedReads{InMemoryStorage: graph.NewInMemory()}
	g := graph.NewWithEngine(engine)
	for i := range size {
		var name any = fmt.Sprintf("n%d", i%(size*9/10))
		if i%50 == 0 {
			name = int64(i)
		}
		if _, err := g.AddNode([]string{"A"}, graph.Properties{"id": int64(i), "name": name}); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			continue
		}
		if _, err := g.AddRel("N", uint64(i-1), uint64(i), graph.Properties{"id": int64(i), "name": name}); err != nil {
			t.Fatal(err)
		}
	}
	var indexes []graph.PropertyIndex
	for _, kind := range indexTypes {
		indexes = append(indexes,
			graph.PropertyIndex{Name: "nodes" + kind, EntityType: "NODE", Label: "A", Type: kind, Property: "name"},
			graph.PropertyIndex{Name: "relationships" + kind, EntityType: "RELATIONSHIP", RelationshipType: "N", Type: kind, Property: "name"})
	}
	catalog := graph.NewIndexCatalog()
	catalog.SetPropertyIndexes(indexes)
	g.SetIndexCatalog(catalog)
	g.Publish()
	return g, engine
}

func TestRangeIndexesFindPrefixes(t *testing.T) {
	g, engine := namedGraph(t, 5000, "RANGE")
	for query, want := range map[string]int{
		"MATCH (a:A) WHERE a.name STARTS WITH 'n12' RETURN a.name":                               120,
		"MATCH (a:A) WHERE a.name STARTS WITH $prefix RETURN a.name":                             120,
		"UNWIND [$prefix] AS p MATCH (a:A) WHERE a.name STARTS WITH p RETURN a.name":             120,
		"MATCH (a:A) WHERE a.name STARTS WITH 'n12' AND a.name < 'n13' RETURN a.name":            120,
		"MATCH ()-[r:N]->() WHERE r.name STARTS WITH 'n12' RETURN r.name":                        120,
		"MATCH (a:A)-[r:N]->(b) WHERE r.name STARTS WITH 'n12' RETURN a.name":                    120,
		"MATCH (a:A) WHERE a.name STARTS WITH 'n1' RETURN a.name LIMIT 3":                        3,
		"MATCH (a:A) WHERE a.name STARTS WITH 'n1' RETURN a.name ORDER BY a.name LIMIT 3":        3,
		"MATCH (a:A) WHERE a.name STARTS WITH 'n1' RETURN a.name ORDER BY a.name DESC LIMIT 3":   3,
		"MATCH (a:A) WHERE a.name STARTS WITH 'n12' AND a.name STARTS WITH 'n123' RETURN a.name": 12,
		"MATCH (a:A) WHERE a.name STARTS WITH 'x' RETURN a.name":                                 0,
		"MATCH (a:A) WHERE a.name STARTS WITH 12 RETURN a.name":                                  0,
		"MATCH (a:A) WHERE a.name STARTS WITH null RETURN a.name":                                0,
	} {
		engine.reads = 0
		result := runP(t, g, query, Params{"prefix": "n12"})
		if len(result.Rows) != want || engine.reads > 1500 && want != 0 {
			t.Errorf("%s returns %d rows with %d reads, want %d", query, len(result.Rows), engine.reads, want)
		}
	}
}

func TestPlansFindPrefixes(t *testing.T) {
	for _, test := range []struct {
		indexes []string
		query   string
		want    string
	}{
		{[]string{"RANGE"}, "MATCH (a:A) WHERE a.name STARTS WITH 'n12' RETURN a", "RANGE INDEX a:A(name) WHERE name STARTS WITH"},
		{[]string{"TEXT"}, "MATCH (a:A) WHERE a.name STARTS WITH 'n12' RETURN a", "TEXT INDEX a:A(name) WHERE name STARTS WITH"},
		{[]string{"RANGE", "TEXT"}, "MATCH (a:A) WHERE a.name STARTS WITH 'n12' RETURN a", "RANGE INDEX a:A(name) WHERE name STARTS WITH"},
		{[]string{"RANGE", "TEXT"}, "MATCH (a:A) USING TEXT INDEX a:A(name) WHERE a.name STARTS WITH 'n12' RETURN a", "TEXT INDEX a:A(name) WHERE name STARTS WITH"},
		{[]string{"RANGE", "TEXT"}, "MATCH (a:A) WHERE a.name CONTAINS 'n12' RETURN a", "TEXT INDEX a:A(name) WHERE name CONTAINS"},
		{[]string{"RANGE"}, "MATCH (a:A) WHERE a.name STARTS WITH $id RETURN a", "RANGE INDEX a:A(name) WHERE name STARTS WITH $id"},
	} {
		g, _ := namedGraph(t, 200, test.indexes...)
		if plan := planBelowResults(t, g, test.query); !strings.HasPrefix(plan, "NodeIndex") || !strings.Contains(plan, test.want) {
			t.Errorf("%v: %s\nplan %q\nwant %q", test.indexes, test.query, plan, test.want)
		}
	}
}

// Indexes on names do not change the rows of a query, nor their order.
func TestPrefixSeeksDoNotChangeResults(t *testing.T) {
	random := rand.New(rand.NewPCG(8, 1))
	plain, _ := namedGraph(t, 60)
	var indexed []*graph.Graph
	for _, kinds := range [][]string{{"RANGE"}, {"TEXT"}, {"RANGE", "TEXT"}} {
		g, _ := namedGraph(t, 60, kinds...)
		indexed = append(indexed, g)
	}
	pick := func(items ...string) string { return items[random.IntN(len(items))] }
	predicate := func(of string) string {
		text := "'" + pick("", "n", "n1", "n2", "n12", "1", "x") + "'"
		return pick(
			of+".name STARTS WITH "+text, of+".name STARTS WITH "+text, of+".name ENDS WITH "+text, of+".name CONTAINS "+text,
			of+".name "+pick("<", "<=", ">", ">=")+" "+text, text+" STARTS WITH "+of+".name", text+" "+pick("<", ">=")+" "+of+".name",
			of+".name > 10", of+".name STARTS WITH $p")
	}
	for range 2000 {
		element, pattern := "a", "(a:A)"
		switch random.IntN(3) {
		case 0:
			element, pattern = "r", pick("()-[r:N]->()", "()-[r:N]-()", "(:A)-[r:N]->(b)")
		case 1:
			pattern = "(a:A)-[:N]->(b:A)"
		}
		query := "MATCH " + pattern + " WHERE " + predicate(element)
		for range random.IntN(3) {
			query += pick(" AND ", " AND ", " OR ") + predicate(element)
		}
		query += fmt.Sprintf(" RETURN %s.name AS name, %[1]s.id AS id", element)
		ordered := random.IntN(2) == 0
		if ordered {
			query += " ORDER BY name" + pick("", " DESC") + ", id" + pick("", " DESC") + pick("", "", " LIMIT 5", " SKIP 2 LIMIT 3")
		}
		params := Params{"p": pick("n", "n1", "")}
		rows := func(g *graph.Graph) []string {
			result := runP(t, g, query, params)
			if !ordered {
				return sortedRows(result)
			}
			found := make([]string, len(result.Rows))
			for i, values := range result.Rows {
				found[i] = fmt.Sprint(values...)
			}
			return found
		}
		want := rows(plain)
		for i, g := range indexed {
			if got := rows(g); !slices.Equal(got, want) {
				t.Fatalf("%s %v\nindexes %d: %v\nwithout: %v", query, params, i, got, want)
			}
		}
	}
}
