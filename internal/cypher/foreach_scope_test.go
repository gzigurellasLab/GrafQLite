package cypher

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// FOREACH can declare a variable again. The new variable exists only inside.
func TestForeachRedeclaresOuterVariables(t *testing.T) {
	const match = "MATCH (n:P)-[r:R]->(m:Q) "
	for _, test := range []struct{ body, want string }{ // want is empty for an error
		{"FOREACH (x IN [1, 2] | CREATE (n:Z {w: x}) SET n.k = x) SET n.a = 1", "[[P map[a:1]] [Q map[]] [Z map[k:1 w:1]] [Z map[k:2 w:2]]] [[P R Q]]"},
		{"FOREACH (x IN [1, 2] | MERGE (n:Z))", "[[P map[]] [Q map[]] [Z map[]]] [[P R Q]]"},
		{"FOREACH (x IN [1] | CREATE (n)-[r:S]->(m) SET r.k = 1)", "[[P map[]] [Q map[]]] [[P R Q] [P S Q]]"},
		{"FOREACH (x IN [1] | MERGE (n)-[r:S]->(m))", "[[P map[]] [Q map[]]] [[P R Q] [P S Q]]"},
		{"FOREACH (x IN [1] | CREATE (n:Z), (n)-[:S]->(m))", "[[P map[]] [Q map[]] [Z map[]]] [[P R Q] [Z S Q]]"},
		{"FOREACH (x IN [1] | CREATE (n:Z) FOREACH (y IN [1] | CREATE (n:Z {w: 2})) SET n.k = 1)", "[[P map[]] [Q map[]] [Z map[w:2]] [Z map[k:1]]] [[P R Q]]"},
		{"FOREACH (x IN [1] | FOREACH (y IN [1] | SET n.a = 1) CREATE (n:Z))", "[[P map[a:1]] [Q map[]] [Z map[]]] [[P R Q]]"},
		{"FOREACH (x IN [1] | CREATE n = (:Z))", "[[P map[]] [Q map[]] [Z map[]]] [[P R Q]]"},
		{"FOREACH (x IN [1] | CREATE (r:Z))", "[[P map[]] [Q map[]] [Z map[]]] [[P R Q]]"},
		{"CALL (n) { FOREACH (x IN [1] | CREATE (n:Z)) }", "[[P map[]] [Q map[]] [Z map[]]] [[P R Q]]"},
		{"FOREACH (x IN [1] | CREATE (n:Z)-[:S]->(m))", ""},
		{"FOREACH (x IN [1] | CREATE (x:Z))", ""},
		{"FOREACH (x IN [1] | CREATE (n:Z) CREATE (n:Z))", ""},
		{"FOREACH (x IN [1] | CREATE (n)-[r:S]->(r))", ""},
		{"FOREACH (x IN [1] | CREATE (n:Z {w: n.name}))", ""},
		// The body has used the outer variable, so it cannot declare it.
		{"FOREACH (x IN [1] | SET n.a = 1 CREATE (n:Z))", ""},
		{"FOREACH (x IN [1] | DELETE r CREATE (n)-[r:S]->(m))", ""},
		{"FOREACH (x IN [1] | CREATE (n)-[:S]->(m) CREATE (n:Z))", ""},
		{"FOREACH (x IN [1] | FOREACH (y IN [n.a] | SET m.a = 1) CREATE (n:Z))", ""},
	} {
		g := graph.New()
		run(t, g, "CREATE (:P)-[:R]->(:Q)")
		query, err := Parse(match + test.body)
		if err == nil {
			_, err = Exec(g, query)
		}
		if test.want == "" {
			if err == nil {
				t.Errorf("%s: accepted", test.body)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", test.body, err)
			continue
		}
		nodes := run(t, g, "MATCH (a) WITH labels(a)[0] AS label, properties(a) AS p RETURN label, p ORDER BY label, p.w, p.k")
		rels := run(t, g, "MATCH (a)-[r]->(b) WITH labels(a)[0] AS a, type(r) AS t, labels(b)[0] AS b RETURN a, t, b ORDER BY t")
		if got := fmt.Sprint(nodes.Rows, " ", rels.Rows); got != test.want {
			t.Errorf("%s:\n got %s\nwant %s", test.body, got, test.want)
		}
	}
}
