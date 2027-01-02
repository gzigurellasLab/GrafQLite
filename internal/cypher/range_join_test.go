package cypher

import (
	"fmt"
	"testing"
)

// Nodes that an index finds by a constant range are found once, and joined by
// the equality. The same values must come as without an index.
func TestRangesOfJoinedNodesAreReadOnce(t *testing.T) {
	g, engine := ringGraph(t, 1000)
	plain, _ := ringGraph(t, 1000)
	plain.SetIndexCatalog(nil)
	for query, limit := range map[string]int{
		"MATCH (a:A), (b:A) WHERE a.id < 300 AND b.id < 300 AND a.group = b.group RETURN count(*) AS n":                         3000,
		"MATCH (a:A), (b:A) WHERE a.id < 300 AND b.id > 700 AND b.id + 1 = a.id + 701 RETURN count(*) AS n":                     3000,
		"MATCH (a:A) WHERE a.id < 300 MATCH (b:A) WHERE b.id < 300 AND b.group * 2 = a.group * 2 RETURN count(*) AS n":          3000,
		"MATCH (a:A), (b:A) WHERE a.id < 300 AND b.id IN range(5, 200) AND a.group = b.group RETURN count(*) AS n":              3000,
		"MATCH (a:A), (b:A) WHERE a.id < 300 AND b.id = a.id + 1 RETURN count(*) AS n":                                          3000,
		"MATCH (a:A), (b:A) WHERE a.id < 100 AND b.id < 300 AND b.id = a.id + 1 RETURN count(*) AS n":                           3000,
		"MATCH (a:A), (b:A) WHERE a.id < 20 AND b.id > a.id AND b.id < a.id + 5 AND a.group = b.group - 1 RETURN count(*) AS n": 3000,
	} {
		engine.reads = 0
		got := fmt.Sprint(run(t, g, query).Rows)
		if engine.reads > limit {
			t.Errorf("%s: %d reads", query, engine.reads)
		}
		if want := fmt.Sprint(run(t, plain, query).Rows); got != want {
			t.Errorf("%s: %s, want %s", query, got, want)
		}
	}
}
