package db

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// The same query returns the same rows in the same order: when it runs again,
// after opening the database again, and after a checkpoint.
func TestEveryOperatorIsDeterministic(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db.gqlite")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		"CREATE INDEX FOR (n:P) ON (n.age)",
		"CREATE INDEX FOR (n:P) ON (n.city, n.age)",
		"CREATE TEXT INDEX FOR (n:P) ON (n.name)",
		"CREATE POINT INDEX FOR (n:P) ON (n.at)",
		"CREATE INDEX FOR ()-[r:KNOWS]-() ON (r.w)",
		"CREATE FULLTEXT INDEX words FOR (n:P|Q) ON EACH [n.name, n.city]",
		"CREATE VECTOR INDEX near FOR (n:P) ON (n.v) OPTIONS {indexConfig: {`vector.dimensions`: 3, `vector.similarity_function`: 'cosine'}}",
		"CREATE CONSTRAINT FOR (n:P) REQUIRE n.id IS UNIQUE",
		`UNWIND range(0, 1999) AS i CREATE (n:P {id: i, age: i % 50, city: 'c' + toString(i % 17), name: 'name ' + toString(i % 97), at: point({x: i % 31, y: i % 29}), v: [1.0 + i % 5, i % 7, i % 3]})
		 FOREACH (_ IN CASE WHEN i % 3 = 0 THEN [1] ELSE [] END | SET n:Q) FOREACH (_ IN CASE WHEN i % 5 = 0 THEN [1] ELSE [] END | SET n:R:S)`,
		"MATCH (a:P) UNWIND [1, 7, 31] AS k MATCH (b:P {id: (a.id * k + 1) % 2000}) CREATE (a)-[:KNOWS {w: (a.id + k) % 11}]->(b)",
		"MATCH (a:P) WHERE a.id % 4 = 0 MATCH (b:P {id: a.id / 2}) CREATE (a)-[:LIKES]->(b)",
		"MATCH (a:P) WHERE a.id % 100 = 99 DETACH DELETE a",
		"MATCH (a:P) WHERE a.id % 10 = 7 REMOVE a:Q SET a.age = a.age + 1, a.extra = a.id",
	} {
		mustQuery(t, d, query)
	}
	queries := []string{
		"MATCH (n) RETURN n.id", "MATCH (n:Q) RETURN n.id", "MATCH (n:Q|R) RETURN n.id", "MATCH (n:Q&R) RETURN n.id", "MATCH (n:!Q) RETURN n.id", "MATCH (n:%) RETURN n.id",
		"MATCH (n:P) RETURN n", "MATCH (n:P {id: 20}) RETURN labels(n), keys(n), properties(n)",
		"MATCH (n:P) WHERE n.age = 7 RETURN n.id", "MATCH (n:P) WHERE n.age IN [9, 3, 9, 1] RETURN n.id", "MATCH (n:P) WHERE 3 < n.age < 6 RETURN n.id",
		"MATCH (n:P) WHERE n.age = 3 OR n.city = 'c4' RETURN n.id", "MATCH (n:P) WHERE n.city = 'c3' AND n.age > 4 RETURN n.id",
		"MATCH (n:P) WHERE n.name CONTAINS '9' RETURN n.id", "MATCH (n:P) WHERE n.name ENDS WITH '1' RETURN n.id", "MATCH (n:P) WHERE n.name STARTS WITH 'name 2' RETURN n.id",
		"MATCH (n:P) WHERE point.distance(n.at, point({x: 3, y: 3})) < 4 RETURN n.id", "MATCH (n:P) WHERE point.withinBBox(n.at, point({x: 1, y: 1}), point({x: 5, y: 5})) RETURN n.id",
		"MATCH (a)-[r]->(b) RETURN a.id, type(r), b.id", "MATCH (a)-[r:KNOWS|LIKES]-(b) RETURN a.id, type(r), b.id LIMIT 3000", "MATCH ()-[r:KNOWS]->() WHERE r.w = 3 RETURN r", "MATCH ()-[r:KNOWS]-() WHERE r.w > 9 RETURN startNode(r).id",
		"MATCH (a:P {id: 5})-[*1..4]->(b) RETURN b.id", "MATCH (a:P {id: 5})-[rs*1..3]-(b) RETURN [r IN rs | type(r)], b.id", "MATCH p = (a:P {id: 5})((x)-[:KNOWS]->(y)){1,4}(b) RETURN [n IN x | n.id], b.id, length(p)",
		"MATCH p = shortestPath((a:P {id: 5})-[*]-(b:P {id: 1500})) RETURN [n IN nodes(p) | n.id]", "MATCH p = allShortestPaths((a:P {id: 5})-[*]-(b:P {id: 1500})) RETURN [n IN nodes(p) | n.id]",
		"MATCH p = ANY SHORTEST (a:P {id: 5})-[:KNOWS]->+(b:R) RETURN [n IN nodes(p) | n.id]", "MATCH p = SHORTEST 3 (a:P {id: 5})-[:KNOWS]->+(b:P {id: 900}) RETURN [n IN nodes(p) | n.id]", "MATCH p = SHORTEST 2 GROUPS (a:P {id: 5})-[:KNOWS]->+(b:P {id: 900}) RETURN [n IN nodes(p) | n.id]",
		"MATCH (n:P) RETURN n.city, count(*)", "MATCH (n:P) RETURN n.city, collect(n.id)", "MATCH (n:P) RETURN DISTINCT n.age", "MATCH (n:P) RETURN collect(DISTINCT n.city)", "MATCH (n:P) RETURN n.city, count(DISTINCT n.age), avg(n.age), stDev(n.age), percentileCont(n.age, 0.3)",
		"MATCH (n:P) RETURN labels(n), count(*)", "MATCH (n:P) RETURN {city: n.city, old: n.age > 25} AS m, count(*)", "MATCH (n:P) RETURN n.id ORDER BY n.age", "MATCH (n:P) RETURN n.id ORDER BY n.city DESC LIMIT 100", "MATCH (n:P) RETURN n.id SKIP 10 LIMIT 100",
		"MATCH (a:R), (b:Q) WHERE a.age = b.age RETURN a.id, b.id", "MATCH (a:R), (b:Q) WHERE a.city = b.city AND a.age < b.age RETURN a.id, b.id", "MATCH (a:R) OPTIONAL MATCH (a)-[:LIKES]->(b) RETURN a.id, b.id",
		"MATCH (a:R) WHERE EXISTS { (a)-[:LIKES]->(:Q) } RETURN a.id", "MATCH (a:R) RETURN a.id, COUNT { (a)--() }, COLLECT { MATCH (a)--(b) RETURN b.id }", "MATCH (a:R) CALL (a) { MATCH (a)-->(b) RETURN b.id AS b LIMIT 2 } RETURN a.id, b",
		"MATCH (n:Q) RETURN n.age AS x UNION MATCH (n:R) RETURN n.age AS x", "MATCH (n:Q) RETURN n.id AS x UNION ALL MATCH (n:R) RETURN n.id AS x",
		"MATCH (a:P {id: 5}), (b:P {id: 900}) MATCH (a)--(x)--(y)--(b) RETURN x.id, y.id", "MATCH (a:P)-->(b:P)-->(c:P)-->(a) RETURN a.id, b.id, c.id",
		"CALL db.index.fulltext.queryNodes('words', 'name c3') YIELD node, score RETURN node.id, score", "CALL db.index.vector.queryNodes('near', 200, [1.0, 2.0, 1.0]) YIELD node, score RETURN node.id, score",
		"CALL db.labels()", "CALL db.relationshipTypes()", "CALL db.propertyKeys()", "CALL db.schema.nodeTypeProperties()", "CALL db.schema.relTypeProperties()", "CALL db.schema.visualization()",
		"SHOW INDEXES YIELD name, type, labelsOrTypes, properties", "SHOW CONSTRAINTS YIELD name, type", "SHOW FUNCTIONS", "SHOW PROCEDURES",
		"EXPLAIN MATCH (a:P {id: 5})-->(b)-->(c:Q) WHERE a.age = c.age RETURN count(*)", "RETURN {b: 1, a: {d: 1, c: 2}} AS m, keys({z: 1, y: 2, x: 3})", "CYPHER 25 MATCH (n:P) WHERE n.age < 9 RETURN n.city, count(*) NEXT RETURN count(*)",
	}
	text := func(query string) string {
		result, err := d.Query(query)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		var out strings.Builder
		fmt.Fprintln(&out, result.Columns, result.Plan)
		rows := result.RawRows
		if rows == nil {
			rows = result.Rows
		}
		for _, row := range rows {
			for _, value := range row {
				out.WriteString(cypher.ValueText(value))
				out.WriteByte('|')
			}
			out.WriteByte('\n')
		}
		return out.String()
	}
	want := map[string]string{}
	check := func(when string) {
		for _, query := range queries {
			got := text(query)
			if first, ok := want[query]; !ok {
				want[query] = got
			} else if got != first {
				a, b := strings.Split(first, "\n"), strings.Split(got, "\n")
				line := 0
				for line < min(len(a), len(b))-1 && a[line] == b[line] {
					line++
				}
				t.Errorf("%s: %s: line %d of %d:\n%.200s\n%.200s", when, query, line, len(a), a[line], b[line])
				want[query] = got
			}
		}
	}
	for range 4 {
		check("again")
	}
	reopen := func() {
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		if d, err = Open(path); err != nil {
			t.Fatal(err)
		}
	}
	reopen()
	check("opened again")
	if err := d.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	reopen()
	check("after a checkpoint")
	d.Close()
}
