package cypher

import (
	"fmt"
	"testing"
)

// A path selector chooses among whole paths. A part of the path that is the
// shortest by itself can be a dead end: here the way 1 -> 2 over R leaves no
// relationship R to go back, but the way over S does.
func TestSelectorChoosesWholePaths(t *testing.T) {
	g := fixture(t)
	run(t, g, "CREATE (a:Stop {k: 1})-[:R]->(b:Hub {k: 2}), (a)-[:S]->(b), (a)-[:R]->(:Goal {k: 3})")
	for _, selector := range []string{"ANY", "ANY SHORTEST", "SHORTEST 1", "ALL SHORTEST", "SHORTEST GROUP"} {
		for _, pattern := range []string{
			"(:Stop) (()-->())+ (:Hub)-[:R]-()-[:R]-(:Goal)",
			"(:Stop) (()-->())+ (:Hub)-[:R]-{2}(:Goal)",
			"(:Stop) (()-->())+ (:Hub) (()-[:R]-()){2} (:Goal)",
			"(:Stop)-->(:Hub) (()-[:R]-()){2} (:Goal)",
			"(:Stop)-->+(:Hub) (()-[:R]-()){2} (:Goal)",
		} {
			query := "MATCH p = " + selector + " " + pattern + " RETURN collect([n IN nodes(p) | n.k])"
			if got := fmt.Sprint(run(t, g, query).Rows[0][0]); got != "[[1 2 1 3]]" {
				t.Errorf("%s\n  gives %s, want [[1 2 1 3]]", query, got)
			}
		}
	}
}
