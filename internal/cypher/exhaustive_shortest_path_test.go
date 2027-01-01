package cypher

import (
	"fmt"
	"strings"
	"testing"
)

func TestExhaustiveShortestPaths(t *testing.T) {
	const match = "MATCH p = shortestPath((a)-[r*..9]->(b)) WHERE "
	for query, want := range map[string]string{
		match + "length(p) > 2 RETURN p":                                                                          "10 'length(p) > 2'",
		match + "a.x = 1 AND length(p) > 2 AND size( nodes(p) ) > 3 RETURN p":                                     "10 'length(p) > 2' and 'size( nodes(p) ) > 3'",
		match + "(length(p) > 2 AND size(r) > 3) AND (a.x = 1 AND r[0].x = 1) RETURN p":                           "10 'length(p) > 2', 'size(r) > 3' and 'r[0].x = 1'",
		match + "length(p) > 2 AND a.x = 1 OR b.x = 1 RETURN p":                                                   "10 'length(p) > 2 AND a.x = 1 OR b.x = 1'",
		match + "2 < length(p) <= 9 RETURN p":                                                                     "10 '2 < length(p) <= 9'",
		match + "NOT (length(p) > 2 AND a.x = 1) AND b.x = 1 RETURN p":                                            "10 'NOT (length(p) > 2 AND a.x = 1)'",
		match + "any(x IN nodes(p) WHERE x.y = 1) RETURN p":                                                       "10 'any(x IN nodes(p) WHERE x.y = 1)'",
		match + "none(x IN r WHERE x.y = length(p)) RETURN p":                                                     "10 'none(x IN r WHERE x.y = length(p))'",
		match + "all(x IN nodes(p)[1..] WHERE x.y = 1) RETURN p":                                                  "10 'all(x IN nodes(p)[1..] WHERE x.y = 1)'",
		match + "EXISTS { (x) WHERE x.y = length(p) } RETURN p":                                                   "10 'EXISTS { (x) WHERE x.y = length(p) }'",
		"MATCH allShortestPaths((a)-[r*..9]->(b)) WHERE size(r) > 1 RETURN a":                                     "6 'size(r) > 1'",
		"MATCH p = shortestPath((a)-[*..9]->(b)), q = shortestPath((c)-[*..9]->(d)) WHERE length(q) > 1 RETURN p": "45 'length(q) > 1'",
		"MATCH p = shortestPath((a)-[*..9]->(b)), (c) WHERE c.x < length(p) AND EXISTS { MATCH q = shortestPath((c)-[*..9]->(d)) WHERE length(q) > 1 } RETURN p": "10 'c.x < length(p)'; 90 'length(q) > 1'",
		match + "all(x IN nodes(p) WHERE x.y = a.y) AND none(x IN relationships(p) WHERE x.y = 1) RETURN p":                                                      "",
		match + "all(x IN r WHERE x.y = 1) AND a.x = 1 RETURN p":                                                                                                 "",
		"MATCH p = shortestPath((a)-[r*..9]->(b)) WITH p WHERE length(p) > 2 RETURN p":                                                                           "",
		"MATCH p = (a)-[*..3]->(b) WHERE length(p) > 2 RETURN p":                                                                                                 "",
	} {
		var got []string
		for _, warning := range ExhaustiveShortestPathWarnings(mustParse(t, query)) {
			status := warning.(map[string]any)
			if status["gql_status"] != "03N92" {
				t.Errorf("%s: %v", query, status)
			}
			text := strings.TrimPrefix(status["status_description"].(string), "info: exhaustive shortest path. The query runs with exhaustive shortest path due to the existential predicate(s) ")
			text = strings.TrimSuffix(text, ". It may be possible to use 'WITH' to separate the 'MATCH' from the existential predicate(s).")
			got = append(got, fmt.Sprint(status["diagnostic_record"].(map[string]any)["_position"].(map[string]any)["offset"], " ", text))
		}
		if strings.Join(got, "; ") != want {
			t.Errorf("%s\n got %q\nwant %q", query, got, want)
		}
	}
}
