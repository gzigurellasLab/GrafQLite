package cypher

import "testing"

// Neo4j 2026.11 gives these errors.
func TestErrorsOfIncompleteQueries(t *testing.T) {
	const (
		nothing    = "Unexpected end of input: expected CYPHER, EXPLAIN, PROFILE or Query"
		modes      = "Can't specify multiple conflicting values for execution mode"
		subpath    = "Sub-path assignment is currently not supported."
		quantified = "Assigning a path in a quantified path pattern is not yet supported."
		hop        = "Invalid input '-': expected a parameter, "
	)
	for query, want := range map[string]string{
		"":                                   nothing,
		" // none":                           nothing,
		"EXPLAIN":                            nothing,
		"PROFILE":                            nothing,
		"CYPHER":                             nothing,
		"CYPHER 25":                          nothing,
		"EXPLAIN PROFILE":                    nothing,
		"EXPLAIN CYPHER 25 runtime=slotted":  nothing,
		"EXPLAIN // nothing":                 nothing,
		"EXPLAIN PROFILE RETURN 1":           modes,
		"PROFILE CYPHER 25 EXPLAIN RETURN 1": modes,
		"EXPLAIN EXPLAIN RETURN 1":           "",
		"MATCH (n = (a)-->(b)) RETURN 1":     subpath,
		"MATCH (n = (a)-->(b) WHERE a.k = 1) RETURN 1":     subpath,
		"CREATE (n = (a)-->(b))":                           subpath,
		"RETURN EXISTS { (n = (a)-->(b)) } AS x":           subpath,
		"MATCH (n = (a)-->(b))+ RETURN 1":                  quantified,
		"MATCH (n = (a)-->(b) RETURN 1":                    "Invalid input 'RETURN': expected a graph pattern, ')' or 'WHERE'",
		"MATCH (n =":                                       "Invalid input '': expected '(', 'allShortestPaths' or 'shortestPath'",
		"MATCH (n:A) USING foo RETURN n":                   "Invalid input 'foo': expected 'EXPAND', 'INDEX', 'POINT INDEX', 'RANGE INDEX', 'TEXT INDEX', 'JOIN ON' or 'SCAN'",
		"MATCH ()-[r]->() USING EXPAND ALL VIA r RETURN r": "`USING EXPAND` is not available in this implementation of Cypher due to lack of support for Expand hints.",
		"MATCH ()-[r*-1]->() RETURN r":                     hop + "'..', 'WHERE', ']', '{' or an integer value",
		"MATCH ()-[r*1-2]->() RETURN r":                    hop + "'..', 'WHERE', ']' or '{'",
		"MATCH ()-[r*..-2]->() RETURN r":                   hop + "'WHERE', ']', '{' or an integer value",
	} {
		_, err := Parse(query)
		got := ""
		if err != nil {
			got = err.Error()
		}
		if want != "" {
			want = "cypher: " + want
		}
		if got != want {
			t.Errorf("%s: error %q, want %q", query, got, want)
		}
	}
}
