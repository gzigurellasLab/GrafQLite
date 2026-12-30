package cypher

import (
	"reflect"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The messages are those of Neo4j 5.26.31 and 2026.11.
func TestShortestPathTakesOneRelationship(t *testing.T) {
	const (
		oneRelationship = "shortestPath(...) requires a pattern containing a single relationship"
		minimalLength   = "shortestPath(...) does not support a minimal length different from 0 or 1"
		predicate       = "Relationship pattern predicates are not supported for variable-length relationships."
	)
	for query, want := range map[string]string{
		"MATCH p = shortestPath((a)) RETURN p":                          oneRelationship,
		"MATCH p = shortestPath((a)-->()-->(b)) RETURN p":               oneRelationship,
		"MATCH p = shortestPath((a)-[*2..]->(b)) RETURN p":              minimalLength,
		"MATCH p = shortestPath((a)-[*3]->(b)) RETURN p":                minimalLength,
		"MATCH p = allShortestPaths((a)-[*2..3]->(b)) RETURN p":         "allShortestPaths(...) does not support a minimal length different from 0 or 1",
		"MATCH p = shortestPath((a)-[* {x: 1}]->(b)) RETURN p":          "shortestPath(...) contains properties. This is currently not supported.",
		"MATCH p = shortestPath((a)-[r WHERE r.x = 1]->(b)) RETURN p":   predicate,
		"MATCH p = shortestPath((a)-[r* WHERE true]->(b)) RETURN p":     predicate,
		"MATCH p = shortestPath((a)-->+(b)) RETURN p":                   "shortestPath(...) contains quantified pattern. This is currently not supported.",
		"CREATE p = shortestPath((a)-[:R]->(b))":                        "shortestPath(...) cannot be used in a CREATE clause, but only in a MATCH clause.",
		"MERGE p = allShortestPaths((a)-[:R]->(b))":                     "allShortestPaths(...) cannot be used in a MERGE clause, but only in a MATCH clause.",
		"MATCH p = shortestPath((a)-[*0..]->(b)) RETURN p":              "",
		"MATCH p = shortestPath((a:A {x: 1})-[r:R*1..4]->(b)) RETURN p": "",
	} {
		err := runErr(t, graph.New(), query)
		if want == "" && err != nil || want != "" && (err == nil || !strings.HasSuffix(err.Error(), want)) {
			t.Errorf("%s\n got %v\nwant %s", query, err, want)
		}
	}
}

func TestShortestPathNamesAListOfRelationships(t *testing.T) {
	g := graph.New()
	run(t, g, "CREATE (:A)-[:R]->(:B)")
	for query, want := range map[string]any{
		"MATCH shortestPath((:A)-[r:R]->(:B)) RETURN size(r)":  int64(1),
		"MATCH shortestPath((:A)-[r:R*]->(:B)) RETURN size(r)": int64(1),
		"MATCH ANY SHORTEST (:A)-[r:R]->(:B) RETURN type(r)":   "R",
	} {
		if got := run(t, g, query).Rows; !reflect.DeepEqual(got, [][]any{{want}}) {
			t.Errorf("%s: got %v, want %v", query, got, want)
		}
	}
}

func TestShortestPathToTheSameNode(t *testing.T) {
	g := graph.New()
	run(t, g, "CREATE (:S {k: 1})-[:R]->(:S {k: 2})-[:R]->(:S {k: 3})")
	rejected := []string{
		"MATCH p = shortestPath((a:S {k: 1})-[*]->(b:S)) RETURN p",
		"MATCH p = shortestPath((a:S {k: 1})-[*]-(a)) RETURN p",
		"MATCH (a:S {k: 1}) MATCH p = shortestPath((a)-[*0..]-(a)) RETURN p",
		"MATCH (a:S {k: 1}), (b:S {k: 1}) MATCH p = allShortestPaths((a)-[*]->(b)) RETURN p",
		"MATCH (a:S {k: 1}) OPTIONAL MATCH p = shortestPath((a)-[*]->(a)) RETURN p",
		"MATCH (a:S), (b:S), p = shortestPath((a)-[*]->(b)) WHERE a.k <= b.k RETURN p",
		"MATCH (a:S), (b:S) MATCH p = shortestPath((a)-[*]->(b)) WHERE length(p) > 1 RETURN p",
		"OPTIONAL MATCH (b:Nope) MATCH p = shortestPath((b)-[*]->(b)) RETURN p",
	}
	for _, query := range rejected {
		if err := runErr(t, g, query); err == nil || !strings.Contains(err.Error(), "does not work when the start and end nodes are the same") {
			t.Errorf("%s: got %v", query, err)
		}
	}
	for query, want := range map[string]int64{
		"MATCH p = shortestPath((a:S)-[*]->(b:S)) WHERE a <> b RETURN count(p)":                                3,
		"MATCH (a:S), (b:S), p = shortestPath((a)-[*]->(b)) WHERE a.k < b.k AND length(p) > 1 RETURN count(p)": 1,
		"MATCH (a:S) OPTIONAL MATCH p = shortestPath((a)-[*]->(b:S)) WHERE a <> b RETURN count(p)":             3,
		"MATCH (a:S), (b:S) OPTIONAL MATCH (c:S), p = shortestPath((a)-[*]->(b)) WHERE a <> b RETURN count(p)": 9,
		"MATCH p = shortestPath((a:S WHERE a.k = 1)-[*]->(b:S WHERE b.k > 1)) RETURN count(p)":                 2,
		"MATCH (a:S), (b:S) MATCH p = shortestPath((a)-[*0..]->(b)) RETURN count(p)":                           6,
		"OPTIONAL MATCH (b:Nope) MATCH (a:S), p = shortestPath((a)-[*]->(b)) RETURN count(p)":                  0,
		"MATCH p = ANY SHORTEST (a:S {k: 1})-[*]->(b:S) RETURN count(p)":                                       2,
	} {
		if got := run(t, g, query).Rows[0][0]; got != want {
			t.Errorf("%s = %v, want %d", query, got, want)
		}
	}
}

func TestShortestPathInExpressions(t *testing.T) {
	g := graph.New()
	run(t, g, "CREATE (a:S {k: 1})-[:R]->(:S {k: 2})-[:R]->(c:S {k: 3}), (a)-[:R]->(:S {k: 4})-[:R]->(c)")
	for query, want := range map[string]any{
		"RETURN length(shortestPath((a)-[:R*]->(b)))":                                       int64(2),
		"RETURN size([p IN allShortestPaths((a)-[:R*]->(b)) WHERE length(p) = 2])":          int64(2),
		"RETURN shortestPath((b)-[:R*]->(a))":                                               nil,
		"RETURN size(allShortestPaths((b)-[:R*]->(a)))":                                     int64(0),
		"RETURN length(shortestPath((b)<-[*]-(a:Other {k: 9})))":                            int64(2),
		"RETURN length(shortestPath((a)-[*0..]->(a)))":                                      int64(0),
		"RETURN shortestPath((a)-->(b)) IS NULL":                                            true,
		"RETURN [x IN [a] | length(shortestPath((x)-[*]->(b)))][0]":                         int64(2),
		"WITH a, b WHERE length(shortestPath((a)-[*]->(b))) = 2 RETURN count(*)":            int64(1),
		"WITH a, b ORDER BY length(shortestPath((a)-[*]->(b))) RETURN count(*)":             int64(1),
		"WITH a, null AS b RETURN shortestPath((a)-[*]->(b))":                               nil,
		"WITH a, null AS b RETURN allShortestPaths((a)-[*]->(b))":                           nil,
		"SET a.l = length(shortestPath((a)-[*]->(b))) RETURN a.l":                           int64(2),
		"RETURN EXISTS { MATCH (c:S {k: 3}) WHERE length(shortestPath((a)-[*]->(c))) = 2 }": true,
		"RETURN size(collect(shortestPath((a)-[*]->(b))))":                                  int64(1),
		"RETURN valueType(shortestPath((a)-[*]->(b)))":                                      "PATH NOT NULL",
	} {
		query = "MATCH (a:S {k: 1}), (b:S {k: 3}) " + query
		if got := run(t, g, query).Rows; !reflect.DeepEqual(got, [][]any{{want}}) {
			t.Errorf("%s = %v, want %v", query, got, want)
		}
	}
}

func TestShortestPathInExpressionsNeedsBoundNodes(t *testing.T) {
	g := graph.New()
	run(t, g, "CREATE (:S {k: 1})-[:R]->(:S {k: 3})")
	for expression, want := range map[string]string{
		"shortestPath((a)-[*]->(c))":               `variable "c" not defined`,
		"shortestPath((a)-[r*]->(b))":              `variable "r" not defined`,
		"shortestPath((a)-[*]->())":                "A shortestPath(...) requires bound nodes when not part of a MATCH clause.",
		"allShortestPaths((:S)-[*]->(b))":          "A allShortestPaths(...) requires bound nodes when not part of a MATCH clause.",
		"shortestPath((a WHERE a.k = 1)-[*]->(b))": "Node pattern predicates are not allowed in an expression, but only in a MATCH clause or inside a pattern comprehension",
		"shortestPath((a)-->()-->(b))":             "requires a pattern containing a single relationship",
		"shortestPath((a)-[*2..]->(b))":            "does not support a minimal length different from 0 or 1",
		"shortestPath((a)-[*]->(a))":               "does not work when the start and end nodes are the same",
		"size(shortestPath((a)-[*]->(b)))":         "Type mismatch: expected String, List<T> or Vector but was Path",
		"NOT shortestPath((a)-[*]->(b))":           "Type mismatch: expected Boolean but was Path",
	} {
		query := "MATCH (a:S {k: 1}), (b:S {k: 3}) RETURN " + expression
		if err := runErr(t, g, query); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s\n got %v\nwant %s", expression, err, want)
		}
	}
}
