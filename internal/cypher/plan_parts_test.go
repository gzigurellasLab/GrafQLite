package cypher

import (
	"slices"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func partsGraph(t *testing.T) *graph.Graph {
	t.Helper()
	g := graph.New()
	run(t, g, "UNWIND range(1, 100) AS i CREATE (:A {k: i})-[:R]->(:B {k: i}), (:C {k: i})")
	catalog := graph.NewIndexCatalog()
	catalog.SetPropertyIndexes([]graph.PropertyIndex{{Name: "i", Label: "A", EntityType: "NODE", Properties: []string{"k"}, Type: "RANGE"}})
	g.SetIndexCatalog(catalog)
	return g
}

// outline writes a plan as Operator(child, child).
func outline(plan map[string]any) string {
	text := plan["operatorType"].(string)
	if details := planDetails(plan); details != "" {
		text += " " + details
	}
	var children []string
	for _, child := range planChildren(plan) {
		children = append(children, outline(child))
	}
	if len(children) != 0 {
		text += " [" + strings.Join(children, "; ") + "]"
	}
	return text
}

func TestPlanShowsEveryPattern(t *testing.T) {
	g := partsGraph(t)
	patterns := []string{"(x:A {k: 1})", "(x:B {k: 1})", "(x:B)", "(x)", "(x:A {k: 1})-[rx:R]->(qx)", "(x:B {k: 1})<-[rx:R]-(qx:A)"}
	for _, before := range []string{"", "UNWIND [1] AS l ", "WITH 1 AS l ", "MATCH (z:C) WITH z, z.k AS l ", "MATCH (z:C) ", "CALL db.labels() YIELD label AS l "} {
		for _, first := range patterns {
			for _, second := range patterns {
				second = strings.ReplaceAll(strings.ReplaceAll(second, "qx", "qy"), "x", "y")
				for _, between := range []string{", ", " MATCH ", " OPTIONAL MATCH ", " WITH * MATCH ", " WITH * LIMIT 5 MATCH "} {
					query := before + "MATCH " + first + between + second + " RETURN x, y"
					text := outline(planChildren(run(t, g, "EXPLAIN "+query).Plan)[0])
					for _, name := range []string{"x", "y"} {
						if !strings.Contains(text, " "+name) && !strings.Contains(text, "("+name) {
							t.Errorf("%s\nthe plan has no %s: %s", query, name, text)
						}
					}
				}
			}
		}
	}
}

func TestPlansOfSeveralParts(t *testing.T) {
	g := partsGraph(t)
	for query, want := range map[string]string{
		"UNWIND [1] AS l MATCH (x:A {k: l}) MATCH (y:B) RETURN x, y": "Apply [Unwind [1] AS l; " +
			"CartesianProduct [NodeIndexSeek x:A(k = l) range index i; NodeByLabelScan y:B]]",
		"MATCH (x:A {k: 1}) WITH * LIMIT 5 MATCH (y:A {k: 1})-[ry:R]->(qy) RETURN x, y": "Apply [Limit 5 [NodeIndexSeek x:A(k = 1) range index i]; " +
			"Expand(All) (y)-[ry:R]->(qy) [NodeIndexSeek y:A(k = 1) range index i]]",
		"MATCH (x:A {k: 1}) OPTIONAL MATCH (y:A {k: x.k})-[ry:R]->(qy) RETURN x, y": "Apply [NodeIndexSeek x:A(k = 1) range index i; " +
			"Optional [Expand(All) (y)-[ry:R]->(qy) [NodeIndexSeek y:A(k = x.k) range index i]]]",
		"UNWIND [1] AS l MATCH (x:A {k: 1}), (y:B) WHERE y.k = x.k + l AND y.k > l RETURN x, y": "Filter y.k = (x.k + l) [Apply [Unwind [1] AS l; " +
			"CartesianProduct [NodeIndexSeek x:A(k = 1) range index i; Filter y.k > l [NodeByLabelScan y:B]]]]",
		"MATCH (z:C) WITH z LIMIT 3 MATCH (x:A), (z)-[r]->(q) RETURN x, q": "Apply [Limit 3 [NodeByLabelScan z:C]; " +
			"CartesianProduct [Expand(All) (z)-[r]->(q) [Argument]; NodeByLabelScan x:A]]",
	} {
		result := run(t, g, "PROFILE "+query)
		if got := outline(planChildren(result.Profile)[0]); got != want {
			t.Errorf("%s\n got %s\nwant %s", query, got, want)
		}
		if got := outline(planChildren(run(t, g, "EXPLAIN "+query).Plan)[0]); got != want {
			t.Errorf("EXPLAIN %s\n got %s\nwant %s", query, got, want)
		}
		if plain := run(t, g, query); len(plain.Rows) != len(result.Rows) || !slices.Equal(plain.Columns, result.Columns) {
			t.Errorf("%s: PROFILE changes the result", query)
		}
	}
}
