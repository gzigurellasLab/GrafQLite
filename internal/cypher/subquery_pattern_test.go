package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestSubqueryWithoutMatchTakesAnyGraphPattern(t *testing.T) {
	g := graph.New()
	// Two routes from a to b, one of them with two relationships.
	if _, err := Exec(g, mustParse(t, "CREATE (a:A)-[:R]->(b:B), (a)-[:R]->(:C)-[:R]->(b)")); err != nil {
		t.Fatal(err)
	}
	for body, want := range map[string]int64{
		"(a)-->(), (b:B)":                              2,
		"(a)-->(x), (a)-->(y) WHERE x:B":               1,
		"p = (a)-->()":                                 2,
		"p = (a)-->+(:B) WHERE length(p) = 2":          1,
		"ANY SHORTEST (a)-->+(:B)":                     1,
		"SHORTEST 2 (a)-->+(:B)":                       2,
		"SHORTEST 1 GROUPS (a)-->+(:B)":                1,
		"ALL SHORTEST (a)-->+(:B)":                     1,
		"ANY (a)-->+(:B)":                              1,
		"ALL PATHS (a)-->+(:B)":                        2,
		"p = SHORTEST 2 (a)-->+(:B) WHERE length(p)=2": 1,
		"shortestPath((a)-[*]->(:B))":                  1,
		"allShortestPaths((a)-[*]->(:B))":              1,
		"p = shortestPath((a)-[*]->(:B))":              1,
	} {
		result, err := Exec(g, mustParse(t, "MATCH (a:A) RETURN COUNT { "+body+" }, EXISTS { "+body+" }"))
		if err != nil {
			t.Errorf("COUNT { %s }: %v", body, err)
			continue
		}
		if got := result.Rows[0]; got[0] != want || got[1] != (want > 0) {
			t.Errorf("COUNT and EXISTS { %s } = %v, want %d", body, got, want)
		}
	}
}

func TestSubqueryPatternErrors(t *testing.T) {
	for _, query := range []string{
		"MATCH (a) RETURN COLLECT { p = (a) }",
		"MATCH (a) RETURN COUNT { (a)-->(), }",
		"MATCH (a) RETURN COUNT { p = }",
		"MATCH (a) RETURN COUNT { (a)-->(b) RETURN b }",
		"MATCH (a) RETURN COUNT { ANY SHORTEST (a)-->+(b), (c) }",
		"MATCH p = (a) RETURN COUNT { p = (a)-->() }",
	} {
		parsed, err := Parse(query)
		if err == nil {
			_, err = Exec(graph.New(), parsed)
		}
		if err == nil {
			t.Errorf("%s: want an error", query)
		}
	}
}
