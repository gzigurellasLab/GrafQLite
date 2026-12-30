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
