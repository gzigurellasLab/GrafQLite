package cypher

import (
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// The errors are those of Neo4j 2026.11.
func TestShortestPathErrorPlaces(t *testing.T) {
	const (
		length    = " function must be 0 or 1."
		predicate = "42N37 Relationship pattern predicates cannot be use in variable length relationships."
		mixed     = "42I39 Mixing the shortestPath() function with path selectors, explicit match modes or explicit path modes is not allowed."
		bound     = "42N66 Bound relationships are not allowed in calls to the shortestPath() function."
	)
	for query, want := range map[string]string{
		"MATCH p = shortestPath((a)-[*^2..3]->(b)) RETURN p":                 "42I08 The lower bound of the variable length relationship used in the shortestPath()" + length,
		"MATCH p = allShortestPaths((a)-[r:T*^3]->(b)) RETURN p":             "42I08 The lower bound of the variable length relationship used in the allShortestPaths()" + length,
		"MATCH p = ^shortestPath((a)) RETURN p":                              "42N40 The shortestPath() function must contain one relationship pattern.",
		"MATCH p = ^shortestPath((a)-[* {x: 1}]->(b)) RETURN p":              "42N56 Properties are not supported in the shortestPath() function.",
		"MATCH p = shortestPath((a)^-->+(b)) RETURN p":                       "42I23 The shortestPath() function cannot contain a quantified path pattern.",
		"MATCH p = shortestPath((a) ^((x)-->(y))+ (b)) RETURN p":             "42I23 The shortestPath() function cannot contain a quantified path pattern.",
		"MATCH p = shortestPath((a)-[r* WHERE r.x ^= 1]->(b)) RETURN p":      predicate,
		"MATCH p = shortestPath((a)-[r WHERE r.x ^= 1]->(b)) RETURN p":       predicate,
		"MATCH (a)-[r* WHERE r.x ^= 1]->(b) RETURN r":                        predicate,
		"MATCH (a), (b) RETURN shortestPath((a WHERE a.x ^= 1)-[*]->(b))":    "42I32 Node and relationship pattern predicates cannot be used in an expression. They can only be used in a `MATCH` clause or inside a pattern comprehension.",
		"MATCH (a), (b) RETURN ^allShortestPaths((a)-[*]->())":               "42N65 The allShortestPaths() function requires bound node variables when it is not part of a 'MATCH ...'.",
		"MATCH (a), (b) RETURN ^SHORTESTPATH(a)":                             "22N27 Invalid input 'argument' for shortestPath. Expected to be pattern.",
		"MATCH (a), (b) RETURN 1, ^shortestPath()":                           "42I13 expected 1 but got 0. The procedure or function shortestPath() has the signature: shortestPath(pathPattern :: PATH) :: PATH.",
		"MATCH (a), (b) RETURN ^allShortestPaths(1, 2)":                      "42I13 expected 1 but got 2. The procedure or function allShortestPaths() has the signature: allShortestPaths(pathPattern :: PATH) :: LIST<PATH>.",
		"MATCH ANY ^shortestPath((a)-[*]->(b)) RETURN 1":                     mixed,
		"MATCH p = ALL SHORTEST ^shortestPath((a)-[*]->(b)) RETURN 1":        mixed,
		"MATCH (a)-[r]->(b) MATCH p = shortestPath((a)^-[r*]->(b)) RETURN p": bound,
		"MATCH (a)-[r]->(b) MATCH p = shortestPath((a)^<-[r]-(b)) RETURN p":  bound,
		"MATCH (a)-[r]->(b), p = shortestPath((a)^-[r]->(b)) RETURN p":       bound,
		"MATCH p = shortestPath(^) RETURN p":                                 "42I06 Invalid input ')', expected: '('.",
		"MATCH p = allShortestPaths(^a) RETURN p":                            "42I06 Invalid input 'a', expected: '('.",
		"MATCH p = shortestPath ^RETURN p":                                   "42I06 Invalid input 'RETURN', expected: '('.",
		"MATCH p = shortestPath((a)-[*]->(b) ^RETURN p":                      "42I06 Invalid input 'RETURN', expected: '(', ')', '-' or '<'.",
		"MATCH shortestPath(^shortestPath((a)-[*]->(b))) RETURN 1":           "42I06 Invalid input 'shortestPath', expected: '('.",
	} {
		offset := strings.Index(query, "^")
		query = strings.Replace(query, "^", "", 1)
		parsed, err := Parse(query)
		if err == nil {
			err = AnalyzeQuery(parsed)
		}
		if err == nil {
			t.Errorf("%s: got no error, want %s", query, want)
			continue
		}
		if _, place := ErrorPlace(err, query); place["offset"] != int64(offset) {
			t.Errorf("%s: got the offset %v, want %d", query, place["offset"], offset)
		}
		code, description, _ := strings.Cut(want, " ")
		if status := gqlstatus.Of(err); status == nil || status.Cause == nil || status.Cause.Code != code || !strings.HasSuffix(status.Cause.Description(), description) {
			t.Errorf("%s: got %v, want %s", query, err, want)
		}
	}
}
