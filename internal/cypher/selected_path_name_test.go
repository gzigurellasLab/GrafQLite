package cypher

import (
	"fmt"
	"testing"
)

// The name of a path in the parentheses after a path selector is visible in
// the rest of the query.
func TestNameOfTheSelectedPath(t *testing.T) {
	g := fixture(t)
	run(t, g, "CREATE (a:From {k: 1})-[:TO]->(b:Goal {k: 2})-[:TO]->(c:Goal {k: 3}), (a)-[:TO]->(c)")
	for _, test := range []struct{ query, want string }{
		{"MATCH SHORTEST 1 (p = (:From)-[:TO]->+(b:Goal)) RETURN collect(length(p))", "[1 1]"},
		{"MATCH SHORTEST 1 (p = (:From)-[:TO]->+(b:Goal) WHERE length(p) > 1) RETURN collect(length(p))", "[2]"},
		{"MATCH q = ANY SHORTEST (p = (:From)-[:TO]->+(b:Goal {k: 3})) RETURN q = p", "true"},
		{"MATCH ANY SHORTEST (p = (:From)-[:TO]->+(b:Goal)) WHERE b.k = 3 RETURN length(p)", "1"},
		{"MATCH ALL SHORTEST (p = (:From) ((a)-[r:TO]->(b))+ (:Goal {k: 3})) RETURN length(p) + size(r)", "2"},
		{"MATCH (a:From) MATCH SHORTEST 2 (p = (a)-[:TO]->+(:Goal {k: 3})) RETURN sum(length(p))", "3"},
		{"OPTIONAL MATCH ANY SHORTEST (p = (:Missing)-[:TO]->+(:Goal)) RETURN p IS NULL", "true"},
		{"MATCH ANY SHORTEST (p = (:From)-[:TO]->+(:Goal {k: 3})) WITH * RETURN size(nodes(p))", "2"},
		{"MATCH (a:From) RETURN COUNT { ANY SHORTEST (p = (a)-[:TO]->+(:Goal)) WHERE length(p) = 1 }", "2"},
		{"MATCH (a:From) RETURN COLLECT { MATCH ANY SHORTEST (p = (a)-[:TO]->+(:Goal)) RETURN length(p) }", "[1 1]"},
	} {
		result := run(t, g, test.query)
		if len(result.Rows) != 1 {
			t.Errorf("%s\n  %d rows, want 1", test.query, len(result.Rows))
			continue
		}
		if got := fmt.Sprint(result.Rows[0][0]); got != test.want {
			t.Errorf("%s\n  gives %s, want %s", test.query, got, test.want)
		}
	}
	runErr(t, g, "MATCH ANY SHORTEST (p = (:From)-[:TO]->+(b:Goal)) MATCH (p)-->() RETURN 1")
	runErr(t, g, "MATCH (a:From) MATCH ANY SHORTEST (a = (x)-[:TO]->+(b)) RETURN 1")
	runErr(t, g, "MATCH ANY SHORTEST (p = (p)-[:TO]->+(b)) RETURN 1")
	runErr(t, g, "MATCH p = ANY SHORTEST (p = (a)-[:TO]->+(b)) RETURN 1")
}
