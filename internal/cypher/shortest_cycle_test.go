package cypher

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The results are those of Neo4j 2026.11.
func TestShortestPathsReturnToTheirStart(t *testing.T) {
	g := graph.New()
	run(t, g, "CREATE (a:Cyc {id: 1})-[:K]->(b:Cyc {id: 2})-[:K]->(a), (b)-[:K]->(:Cyc {id: 3})")
	for pattern, want := range map[string]string{
		"ANY SHORTEST (a:Cyc)-[:K]->+(b:Cyc)":                 "[[1 1 2] [1 2 1] [1 3 2] [2 1 1] [2 2 2] [2 3 1]]",
		"ANY SHORTEST (a:Cyc {id: 1})-[:K]->+(b:Cyc {id: 1})": "[[1 1 2]]",
		"ALL SHORTEST (a:Cyc)-[:K]-+(b:Cyc)": "[[1 1 2] [1 1 2] [1 2 1] [1 2 1] [1 3 2] [1 3 2] [2 1 1] [2 1 1] [2 2 2] [2 2 2] [2 3 1] " +
			"[3 1 2] [3 1 2] [3 2 1]]",
		"ANY SHORTEST (a:Cyc)-[:K]->{2,5}(b:Cyc)": "[[1 1 2] [1 3 2] [2 2 2] [2 3 3]]",
		"ANY SHORTEST (a:Cyc)-[:K]->*(b:Cyc)":     "[[1 1 0] [1 2 1] [1 3 2] [2 1 1] [2 2 0] [2 3 1] [3 3 0]]",
	} {
		if got := fmt.Sprint(run(t, g, "MATCH p = "+pattern+" RETURN a.id, b.id, length(p) ORDER BY a.id, b.id").Rows); got != want {
			t.Errorf("%s:\ngot  %s\nwant %s", pattern, got, want)
		}
	}
}

// The shortest paths are those of all paths that have the least length.
func TestShortestPathsAreTheShortestOfAllPaths(t *testing.T) {
	random := rand.New(rand.NewPCG(5, 6))
	for round := range 12 {
		g := graph.New()
		size := []uint64{4, 6, 18}[round%3]
		for i := range size {
			if _, err := g.AddNode([]string{[]string{"A", "B"}[i%2]}, graph.Properties{"id": int64(i)}); err != nil {
				t.Fatal(err)
			}
		}
		for i := range 8 {
			if _, err := g.AddRel([]string{"N", "M"}[i%3/2], random.Uint64N(min(size, 7)), random.Uint64N(min(size, 7)), graph.Properties{"w": int64(i)}); err != nil {
				t.Fatal(err)
			}
		}
		for _, relationship := range []string{"-[r]->%s", "<-[r:N]-%s", "-[r]-%s", "-[r:M|N]-%s", "-[r WHERE r.w > 3]-%s"} {
			for _, quantifier := range []string{"+", "*", "{1,3}", "{2,4}"} {
				relationship := fmt.Sprintf(relationship, quantifier)
				for _, ends := range [][2]string{{"(a)", "(b)"}, {"(a:A)", "(b:B)"}, {"(a:A)", "(b:A)"}, {"(a)", "(b {id: 2})"}} {
					for _, first := range []string{"", "MATCH (a) WITH a WHERE a.id < 7 ", "MATCH (b) WITH b WHERE b.id < 7 "} {
						pattern := ends[0] + relationship + ends[1]
						returned := " RETURN id(a), id(b), [x IN r | id(x)]"
						all := sortedRows(run(t, g, first+"MATCH p = "+pattern+" WITH a, b, collect({r: r, size: size(r)}) AS paths, min(size(r)) AS least "+
							"UNWIND [x IN paths WHERE x.size = least | x.r] AS r"+returned))
						if got := sortedRows(run(t, g, first+"MATCH p = ALL SHORTEST "+pattern+returned)); !slices.Equal(got, all) {
							t.Fatalf("round %d: %sALL SHORTEST %s:\ngot  %v\nwant %v", round, first, pattern, got, all)
						}
						for _, selector := range []string{"ANY SHORTEST ", "ANY ", "SHORTEST 1 GROUPS "} {
							lengths := " RETURN DISTINCT id(a), id(b)"
							if selector != "ANY " {
								lengths += ", size(r)"
							}
							want := sortedRows(run(t, g, first+"MATCH p = ALL SHORTEST "+pattern+lengths))
							if got := sortedRows(run(t, g, first+"MATCH p = "+selector+pattern+lengths)); !slices.Equal(got, want) {
								t.Fatalf("round %d: %s%s%s:\ngot  %v\nwant %v", round, first, selector, pattern, got, want)
							}
						}
					}
				}
			}
		}
	}
}

// SHORTEST k and SHORTEST k GROUPS return the first of all paths by length,
// also those that pass one of their ends before they stop there.
func TestRankedPathsAreTheFirstOfAllPaths(t *testing.T) {
	random := rand.New(rand.NewPCG(7, 8))
	for round := range 12 {
		g := graph.New()
		size := []uint64{5, 18}[round%2]
		for i := range size {
			if _, err := g.AddNode([]string{[]string{"A", "B"}[i%2]}, graph.Properties{"id": int64(i)}); err != nil {
				t.Fatal(err)
			}
		}
		for i := range 8 {
			if _, err := g.AddRel([]string{"N", "M"}[i%3/2], random.Uint64N(5), random.Uint64N(5), graph.Properties{"w": int64(i)}); err != nil {
				t.Fatal(err)
			}
		}
		for _, relationship := range []string{"-[r]->%s", "<-[r:N]-%s", "-[r]-%s", "-[r WHERE r.w > 1]-%s"} {
			for _, quantifier := range []string{"+", "*", "{1,3}", "{2,4}"} {
				relationship := fmt.Sprintf(relationship, quantifier)
				for _, ends := range [][2]string{{"(a)", "(b)"}, {"(a:A)", "(b:B)"}, {"(a)", "(b {id: 2})"}} {
					for _, first := range []string{"", "MATCH (a) WITH a WHERE a.id < 7 ", "MATCH (b) WITH b WHERE b.id < 7 "} {
						pattern := ends[0] + relationship + ends[1]
						all := first + "MATCH p = " + pattern + " WITH a, b, size(r) AS length, [x IN r | id(x)] AS r ORDER BY length WITH a, b, collect(length) AS lengths, collect(r) AS paths "
						returned := " RETURN id(a), id(b), size(r)"
						want := sortedRows(run(t, g, all+"UNWIND lengths[..3] AS length RETURN id(a), id(b), length"))
						if got := sortedRows(run(t, g, first+"MATCH p = SHORTEST 3 "+pattern+returned)); !slices.Equal(got, want) {
							t.Fatalf("round %d: %sSHORTEST 3 %s:\ngot  %v\nwant %v", round, first, pattern, got, want)
						}
						want = sortedRows(run(t, g, all+"WITH *, [i IN range(0, size(lengths) - 1) WHERE i = 0 OR lengths[i] > lengths[i - 1] | lengths[i]][..2] AS groups "+
							"UNWIND paths AS r WITH * WHERE size(r) IN groups RETURN id(a), id(b), r"))
						if got := sortedRows(run(t, g, first+"MATCH p = SHORTEST 2 GROUPS "+pattern+" RETURN id(a), id(b), [x IN r | id(x)]")); !slices.Equal(got, want) {
							t.Fatalf("round %d: %sSHORTEST 2 GROUPS %s:\ngot  %v\nwant %v", round, first, pattern, got, want)
						}
					}
				}
			}
		}
	}
}

// The results are those of Neo4j 2026.11.
func TestRankedPathsPassTheirEnds(t *testing.T) {
	g := graph.New()
	run(t, g, "CREATE (a:Cyc {id: 1})-[:K]->(b:Cyc {id: 2})-[:K]->(c:Cyc {id: 3})-[:K]->(b), (c)-[:K]->(a)")
	run(t, g, "UNWIND range(4, 30) AS i CREATE (:Other {id: i})")
	for pattern, want := range map[string]string{
		"SHORTEST 3 (a:Cyc {id: 1})-[:K]->+(b:Cyc {id: 2})": "[[[1 2]] [[1 2 3 2]]]",
		"SHORTEST 2 GROUPS (a:Cyc {id: 1})-[:K]->+(b:Cyc)":  "[[[1 2]] [[1 2 3]] [[1 2 3 1]] [[1 2 3 2]]]",
	} {
		for _, query := range []string{"MATCH p = " + pattern, "MATCH (b:Cyc) MATCH p = " + pattern} {
			if got := fmt.Sprint(run(t, g, query+" RETURN [x IN nodes(p) | x.id] AS ids ORDER BY ids").Rows); got != want {
				t.Errorf("%s:\ngot  %s\nwant %s", query, got, want)
			}
		}
	}
}
