package cypher

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The rows of a selector must be some of those that MATCH ALL finds: the right
// number of paths for each pair of ends, and of the right lengths.
func TestSelectedPathsAreAmongAllPaths(t *testing.T) {
	patterns := []string{
		`(:A)--+(:B)`,
		`(a:A)-[r*]->(b)`,
		`(a)-[r:K*0..3]-(b:B)`,
		`(a {n: 1})-[r*2..4]-(b {n: 2})`,
		`(a {n: 1})-[r*2..]->({n: 1})`,
		`(a:A) ((x)-[r]->(y)<-[s]-(z))+ (b)`,
		`(a) ((x)-[r]-(y) WHERE r.w > 1)+ (b:B)`,
		`(a) ((x)-[r]-(y WHERE y.n > x.n))* (b)`,
		`(a) ((x)-[r]-(y WHERE y.n > a.n))* (b)`,
		`((x)-[r:K]-(y)){2,3}`,
		`(a:A)-[t]->(m) ((x)-[r]-(y))* (:B)-[q]-(c)`,
		`(a)-[t]->(m)-[q:K|L]-(c WHERE c.n >= a.n)`,
		`((a)-[r*]-(b) WHERE a.n = 1 AND b.n > a.n AND size(r) > 1)`,
		`((a) ((x)-[r]-(y))+ (b) WHERE a.n < 2 AND b.n = 3 AND size(x) <> 2)`,
		`(a {n: 1}) ((x)-[r]-(y))+ (m) ((u)-[s]->(v)){0,2} (b)`,
		`(a) ((x)-[r]-(y {n: x.n}))+ (b)`,
		`(a)-[r]-(b)-[s {w: r.w}]-(c)`,
	}
	selectors := []struct {
		text string
		keep func(lengths []int) []int
	}{
		{"ANY SHORTEST", func(l []int) []int { return l[:1] }},
		{"SHORTEST 3", func(l []int) []int { return l[:min(3, len(l))] }},
		{"ALL SHORTEST", func(l []int) []int { return firstLengths(l, 1) }},
		{"SHORTEST 2 GROUPS", func(l []int) []int { return firstLengths(l, 2) }},
	}
	random := rand.New(rand.NewSource(7))
	for round := range 4 {
		g := graph.New()
		nodes, relationships := 3+random.Intn(4), 4+random.Intn(5)
		for i := range nodes {
			run(t, g, fmt.Sprintf(`CREATE (:%s {n: %d})`, []string{"A", "B", "A:B", "C"}[random.Intn(4)], i%4))
		}
		for range relationships {
			run(t, g, fmt.Sprintf(`MATCH (a), (b) WHERE id(a) = %d AND id(b) = %d CREATE (a)-[:%s {w: %d}]->(b)`,
				random.Intn(nodes), random.Intn(nodes), []string{"K", "L"}[random.Intn(2)], random.Intn(3)))
		}
		for _, pattern := range patterns {
			for _, mode := range []string{"", "ACYCLIC "} {
				if mode != "" && strings.Contains(pattern, "[r*") || mode != "" && strings.Contains(pattern, "K*") || mode != "" && strings.HasPrefix(pattern, "((a)") {
					continue
				}
				all := pathsByEnds(t, g, "MATCH p = "+mode+pattern)
				for _, selector := range selectors {
					query := "MATCH p = " + selector.text + " " + mode + pattern
					if mode != "" && strings.Contains(selector.text, "GROUPS") {
						continue
					}
					got := pathsByEnds(t, g, query)
					if len(got) != len(all) {
						t.Fatalf("round %d: %s finds paths for %d pairs of ends, want %d", round, query, len(got), len(all))
					}
					for ends, paths := range all {
						want := selector.keep(lengthsOf(paths))
						if lengths := lengthsOf(got[ends]); !slices.Equal(lengths, want) {
							t.Fatalf("round %d: %s: ends %s have paths of the lengths %v, want %v of %v", round, query, ends, lengths, want, lengthsOf(paths))
						}
						left := slices.Clone(paths)
						for _, path := range got[ends] {
							at := slices.Index(left, path)
							if at < 0 {
								t.Fatalf("round %d: %s finds %s, which is not in %v", round, query, path, paths)
							}
							left = slices.Delete(left, at, at+1)
						}
					}
				}
			}
		}
	}
}

// In this graph the paths between two people are too many to list them all.
func TestSelectedPathsInGraphWithManyPaths(t *testing.T) {
	g := graph.New()
	random := rand.New(rand.NewSource(5))
	run(t, g, `UNWIND range(0, 129) AS i CREATE (:P {n: i})`)
	run(t, g, `UNWIND range(0, 37) AS i CREATE (:M {n: i})`)
	for movie := range 38 {
		for _, person := range random.Perm(130)[:7] {
			run(t, g, fmt.Sprintf(`MATCH (p:P {n: %d}), (m:M {n: %d}) CREATE (p)-[:A]->(m)`, person, movie))
		}
	}
	for _, shape := range []string{
		`(:P {n: 1})--+(:P {n: 2})`,
		`(a:P {n: 1})-[r*]-(b:P {n: 2})`,
		`(:P {n: 1}) ((x)-[r]-(y))+ (:P {n: 2})`,
		`(a:P {n: 1}) ((x:P)-[r]-(m:M)-[s]-(y:P))+ (b:P {n: 2})`,
		`(a:P {n: 1}) ((x)-[r]-(y))+ (:M)-[t]-(b:P {n: 2})`,
		`(a:P {n: 1})-[t]-(:M) ((x)-[r]-(y))+ (b:P {n: 2})`,
		`((a:P)-[r*]-(b:P) WHERE a.n = 1 AND b.n = 2)`,
	} {
		shortest := run(t, g, `CYPHER 25 MATCH p = ANY SHORTEST `+shape+` RETURN length(p)`).Rows
		all := run(t, g, `CYPHER 25 MATCH p = ALL SHORTEST `+shape+` RETURN count(p), min(length(p)), max(length(p))`).Rows[0]
		groups := run(t, g, `CYPHER 25 MATCH p = SHORTEST 2 GROUPS `+shape+` RETURN count(DISTINCT length(p)), min(length(p))`).Rows[0]
		if len(shortest) != 1 || all[0] == int64(0) || all[1] != shortest[0][0] || all[2] != shortest[0][0] || groups[0] != int64(2) || groups[1] != all[1] {
			t.Errorf("%s: ANY %v, ALL %v, GROUPS %v", shape, shortest, all, groups)
		}
	}
	// Nothing leads back to a person in one movie.
	run(t, g, `MATCH (m:M {n: 1}) CREATE (:P {n: 500})-[:A]->(m)`)
	if rows := run(t, g, `CYPHER 25 MATCH p = ANY SHORTEST (:P {n: 500}) ((x)-[r]-(y))+ (:P {n: 500}) RETURN p`).Rows; len(rows) != 0 {
		t.Errorf("%d paths lead back to the start, want none", len(rows))
	}
}

func firstLengths(lengths []int, groups int) []int {
	for i := 1; i < len(lengths); i++ {
		if lengths[i] != lengths[i-1] {
			if groups--; groups == 0 {
				return lengths[:i]
			}
		}
	}
	return lengths
}

func lengthsOf(paths []string) []int {
	var lengths []int
	for _, path := range paths {
		lengths = append(lengths, strings.Count(path, "r"))
	}
	slices.Sort(lengths)
	return lengths
}

// pathsByEnds returns the paths for each pair of ends, with all other columns.
func pathsByEnds(t *testing.T, g *graph.Graph, match string) map[string][]string {
	t.Helper()
	paths := map[string][]string{}
	for _, row := range run(t, g, "CYPHER 25 "+match+" RETURN *").WireRows() {
		var text strings.Builder
		var ends string
		for _, value := range row {
			if path, ok := value.(PathValue); ok {
				if ends != "" {
					t.Fatalf("%s: more than one path in a row", match)
				}
				ends = fmt.Sprint(path[0].(*graph.Node).ID, " ", path[len(path)-1].(*graph.Node).ID)
				for _, element := range path {
					if relationship, ok := element.(*graph.Relationship); ok {
						fmt.Fprint(&text, "r", relationship.ID, " ")
					}
				}
			}
		}
		text.WriteString("| ")
		for _, value := range row {
			if _, ok := value.(PathValue); !ok {
				text.WriteString(strings.ReplaceAll(neo4jStringify(value), "r", "") + " ")
			}
		}
		paths[ends] = append(paths[ends], text.String())
	}
	return paths
}
