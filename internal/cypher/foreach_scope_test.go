package cypher

import (
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// Expected values were measured on Neo4j 5.26 Community.
func TestForeachSeesOuterVariables(t *testing.T) {
	for _, test := range []struct {
		query string
		want  any
	}{
		{`MATCH (n:P) FOREACH (x IN [1,2] | SET n.v = x) RETURN n.v`, int64(2)},
		{`MATCH (n:P) FOREACH (x IN [1,2,3] | SET n.v = coalesce(n.v,0) + x + n.i) RETURN n.v`, int64(9)},
		{`MATCH (n:P) FOREACH (x IN [1] | SET n:A) RETURN n:A`, true},
		{`MATCH (n:P) FOREACH (x IN [1] | REMOVE n.i) RETURN n.i`, nil},
		{`MATCH (n:P) FOREACH (x IN [1] | REMOVE n:P) RETURN n:P`, false},
		{`MATCH (n:P) FOREACH (x IN [1] | DETACH DELETE n) WITH count(*) AS c MATCH (m) RETURN count(m)`, int64(1)},
		{`MATCH (n:P)-[r]->(m) FOREACH (x IN [1] | SET r.v = n.i + m.i) RETURN r.v`, int64(3)},
		{`MATCH (n:P) FOREACH (x IN [1] | CREATE (z:Z) SET z.v = n.i) WITH n MATCH (z:Z) RETURN z.v`, int64(1)},
		{`MATCH (n:P) FOREACH (x IN [1] | MERGE (n)-[:S]->(z:Z) ON CREATE SET z.v = n.i) WITH n MATCH (n)-[:S]->(z) RETURN z.v`, int64(1)},
		{`MATCH (n:P) FOREACH (x IN [1,2] | FOREACH (y IN [10] | SET n.v = coalesce(n.v,0) + x*y)) RETURN n.v`, int64(30)},
		{`MATCH (n:P) FOREACH (x IN [1] | FOREACH (x IN [5] | SET n.v = x)) RETURN n.v`, int64(5)},
		{`MATCH (n:P) FOREACH (n IN [7] | CREATE (:Z {v: n})) WITH n MATCH (z:Z) RETURN z.v`, int64(7)},
		{`CREATE (n:New) FOREACH (x IN [1] | SET n:A) RETURN n:A`, true},
	} {
		t.Run(test.query, func(t *testing.T) {
			g := graph.New()
			run(t, g, `CREATE (:P {i: 1})-[:R]->(:Q {i: 2})`)
			result := run(t, g, test.query)
			if len(result.Rows) != 1 || !reflect.DeepEqual(result.RawRows[0][0], test.want) {
				t.Fatalf("rows = %#v; want %#v", result.RawRows, test.want)
			}
		})
	}
}

func TestForeachKeepsItsVariablesInside(t *testing.T) {
	for _, query := range []string{
		`MATCH (n:P) FOREACH (x IN [1] | SET n.v = 1) RETURN x`,
		`MATCH (n:P) FOREACH (x IN [1] | CREATE (z:Z)) RETURN z`,
		`MATCH (n:P) FOREACH (x IN [1] | SET missing.v = 1)`,
		`MATCH (n:P) WITH n.i AS i FOREACH (x IN [1] | SET n.v = 1)`,
		`MATCH (n:P) FOREACH (x IN [1] | CREATE (x))`,
	} {
		parsed, err := Parse(query)
		if err != nil {
			t.Fatalf("parse %q: %v", query, err)
		}
		if _, err := Exec(graph.New(), parsed); err == nil {
			t.Errorf("%s succeeded; want an undefined or redeclared variable error", query)
		}
	}
}
