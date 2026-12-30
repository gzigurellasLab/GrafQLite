package cypher

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestUnboundedShortestPaths(t *testing.T) {
	for query, want := range map[string][]string{
		"MATCH p = shortestPath((a:A)-[*]->(b:B)) RETURN p":                             {"23 (a:A)-[*]->(b:B)"},
		"MATCH p = SHORTESTPATH( (a {x:1}) <-[ r:R* ]- (b) ) RETURN p":                  {"24 (a {x: 1})<-[r:R*]-(b)"},
		"MATCH (a), (b) RETURN size(allShortestPaths((a)-[*]-(b))) AS l":                {"44 (a)-[*]-(b)"},
		"MATCH (a), (b) WHERE EXISTS { MATCH p = shortestPath((a)-[*]-(b)) } RETURN 1":  {"53 (a)-[*]-(b)"},
		"MATCH p = shortestPath((a)-[*]->(b)), q = shortestPath((b)-[*]->(a)) RETURN 1": {"23 (a)-[*]->(b)", "55 (b)-[*]->(a)"},
		"MATCH p = shortestPath((a)-[*..5]->(b)) RETURN p":                              nil,
		"MATCH p = shortestPath((a)-[*1..]->(b)) RETURN p":                              nil,
		"MATCH p = shortestPath((a)-[*..]->(b)) RETURN p":                               nil,
		"MATCH p = ANY SHORTEST (a)-[*]->(b) RETURN p":                                  nil,
		"MATCH p = (a)-[*]->(b) RETURN p":                                               nil,
	} {
		var got []string
		for _, warning := range ShortestPathWarnings(mustParse(t, query)) {
			status := warning.(map[string]any)
			pattern := strings.TrimPrefix(status["status_description"].(string), "info: unbounded variable length pattern. The provided pattern '")
			pattern = strings.TrimSuffix(pattern, "' is unbounded. Shortest path with an unbounded pattern may result in long execution times. "+
				"Use an upper limit (e.g. '[*..5]') on the number of node hops in your pattern.")
			position := status["diagnostic_record"].(map[string]any)["_position"].(map[string]any)
			got = append(got, fmt.Sprint(position["offset"], " ", pattern))
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s\n got %q\nwant %q", query, got, want)
		}
	}
}

func TestShortestPathOfOneRelationshipIsDeprecated(t *testing.T) {
	for query, want := range map[string][]string{
		"MATCH p = shortestPath((a)-->(b)) RETURN p":                      {"26 shortestPath((a)-->(b)) shortestPath((a)-[*1..1]->(b))"},
		"MATCH p = AllShortestPaths( (a {x:1})<-[r:R|S]-(b:B) ) RETURN p": {"37 allShortestPaths((a {x: 1})<-[r:R|S]-(b:B)) allShortestPaths((a {x: 1})<-[r:R|S*1..1]-(b:B))"},
		"MATCH (a), (b) RETURN shortestPath((a)-[r]-(b)) AS p":            {"38 shortestPath((a)-[r]-(b)) shortestPath((a)-[r*1..1]-(b))"},
		"MATCH p = shortestPath((a)-[*1]->(b)) RETURN p":                  nil,
		"MATCH p = shortestPath((a)-[*]->(b)) RETURN p":                   nil,
	} {
		for _, version := range []string{"5", "25"} {
			var got []string
			for _, warning := range DeprecationWarnings(mustParse(t, query), version) {
				status := warning.(map[string]any)
				old, replacement, _ := strings.Cut(status["status_description"].(string), " is deprecated. It is replaced by ")
				position := status["diagnostic_record"].(map[string]any)["_position"].(map[string]any)
				got = append(got, fmt.Sprint(position["offset"], " ", strings.TrimPrefix(old, "warn: feature deprecated with replacement. "), " ", strings.TrimSuffix(replacement, ".")))
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s, Cypher %s\n got %q\nwant %q", query, version, got, want)
			}
		}
	}
}
