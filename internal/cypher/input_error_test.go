package cypher

import (
	"strings"
	"testing"
)

// The messages are those of Neo4j 5.26, and of 2026.11 for Cypher 25.
func TestSyntaxErrorsSayWhatIsWrongAndWhere(t *testing.T) {
	clauses := strings.NewReplacer(
		"<clauses 1>", "'CALL', 'USING PERIODIC COMMIT', 'CREATE', 'LOAD CSV', 'START DATABASE', 'STOP DATABASE', 'DEALLOCATE', 'DELETE', 'DENY', 'DETACH', 'DROP', 'DRYRUN', 'FINISH', 'GRANT', 'INSERT', 'LIMIT', 'MATCH', 'MERGE', 'NODETACH', 'OFFSET', 'OPTIONAL', 'REALLOCATE', 'REMOVE', 'RENAME', 'RETURN', 'REVOKE', 'ENABLE SERVER', 'SET', 'SHOW', 'SKIP', 'TERMINATE', 'UNWIND', 'USE' or 'WITH'",
		"<clauses 2>", "'CALL', 'CREATE', 'LOAD CSV', 'DELETE', 'DETACH', 'FINISH', 'INSERT', 'LIMIT', 'MATCH', 'MERGE', 'NODETACH', 'OFFSET', 'OPTIONAL', 'REMOVE', 'RETURN', 'SET', 'SKIP', 'UNION', 'UNWIND', 'USE', 'WITH'",
		"<clauses 3>", "'CALL', 'CREATE', 'LOAD CSV', 'DELETE', 'DETACH', 'FINISH', 'INSERT', 'LIMIT', 'MATCH', 'MERGE', 'NODETACH', 'OFFSET', 'OPTIONAL', 'REMOVE', 'RETURN', 'SET', 'SKIP', 'UNION', 'UNWIND', 'USE', 'USING', 'WHERE', 'WITH'",
		"<clauses 4>", "'CALL', 'CREATE', 'LOAD CSV', 'DELETE', 'DETACH', 'FINISH', 'INSERT', 'LIMIT', 'MATCH', 'MERGE', 'NODETACH', 'OFFSET', 'OPTIONAL', 'REMOVE', 'RETURN', 'SET', 'SKIP', 'UNWIND', 'USE' or 'WITH'",
		"<clauses 5>", "'CALL', 'USING PERIODIC COMMIT', 'CREATE', 'LOAD CSV', 'START DATABASE', 'STOP DATABASE', 'DEALLOCATE', 'DELETE', 'DENY', 'DETACH', 'DROP', 'DRYRUN', 'FINISH', 'GRANT', 'INSERT', 'LIMIT', 'MATCH', 'MERGE', 'NODETACH', 'OFFSET', 'OPTIONAL', 'REALLOCATE', 'REMOVE', 'RENAME', 'RETURN', 'REVOKE', 'ENABLE SERVER', 'SET', 'SHOW', 'SKIP', 'TERMINATE', 'UNWIND', 'USE', 'WITH'",
		"<clauses 6>", "'CALL', 'CREATE', 'LOAD CSV', 'DELETE', 'DETACH', 'FILTER', 'FINISH', 'FOR', 'FOREACH', 'INSERT', 'LET', 'LIMIT', 'MATCH', 'MERGE', 'NEXT', 'NODETACH', 'OFFSET', 'OPTIONAL', 'REMOVE', 'RETURN', 'SET', 'SHOW', 'SKIP', 'TERMINATE', 'UNION', 'UNWIND', 'USE', 'WITH'",
		"<clauses 7>", "'CALL', 'CREATE', 'LOAD CSV', 'DELETE', 'DETACH', 'FILTER', 'FINISH', 'FOR', 'FOREACH', 'INSERT', 'LET', 'LIMIT', 'MATCH', 'MERGE', 'NEXT', 'NODETACH', 'OFFSET', 'OPTIONAL', 'REMOVE', 'RETURN', 'SEARCH', 'SET', 'SHOW', 'SKIP', 'TERMINATE', 'UNION', 'UNWIND', 'USE', 'USING', 'WHERE', 'WITH'",
		"<clauses 8>", "'CALL', 'CREATE', 'LOAD CSV', 'START DATABASE', 'STOP DATABASE', 'DEALLOCATE', 'DELETE', 'DENY', 'DETACH', 'DROP', 'DRYRUN', 'FILTER', 'FINISH', 'FOR', 'FOREACH', 'GRANT', 'INSERT', 'LET', 'LIMIT', 'MATCH', 'MERGE', 'NODETACH', 'OFFSET', 'OPTIONAL', 'REALLOCATE', 'REMOVE', 'RENAME', 'RETURN', 'REVOKE', 'ENABLE SERVER', 'SET', 'SHOW', 'SKIP', 'TERMINATE', 'UNWIND', 'USE', 'WHEN', 'WITH'",
		"<clauses 9>", "'CALL', 'CREATE', 'LOAD CSV', 'DELETE', 'DETACH', 'FILTER', 'FINISH', 'FOR', 'FOREACH', 'INSERT', 'LET', 'LIMIT', 'MATCH', 'MERGE', 'NODETACH', 'OFFSET', 'OPTIONAL', 'REMOVE', 'RETURN', 'SET', 'SHOW', 'SKIP', 'TERMINATE', 'UNWIND', 'USE', 'WHEN', 'WITH'",
		"<clauses 10>", "'CALL', 'CREATE', 'LOAD CSV', 'DELETE', 'DETACH', 'FILTER', 'FINISH', 'FOR', 'FOREACH', 'INSERT', 'LET', 'LIMIT', 'MATCH', 'MERGE', 'NODETACH', 'OFFSET', 'OPTIONAL', 'REMOVE', 'RETURN', 'SET', 'SHOW', 'SKIP', 'TERMINATE', 'UNWIND', 'USE', 'WITH'",
	)
	for query, want := range map[string]string{
		"RETURN":                            "Invalid input '': expected an expression, '*' or 'DISTINCT' (line 1, column 7 (offset: 6))",
		"MATCH (n RETURN n":                 "Invalid input 'RETURN': expected a graph pattern, a parameter, ')', ':', 'IS', 'WHERE' or '{' (line 1, column 10 (offset: 9))",
		"RETURN 1 +":                        "Invalid input '': expected an expression (line 1, column 11 (offset: 10))",
		"FOO":                               "Invalid input 'FOO': expected 'FOREACH', 'ALTER', 'ORDER BY', <clauses 1> (line 1, column 1 (offset: 0))",
		"MATCH (n) DELETE n RETURN n.":      "Invalid input '': expected an identifier (line 1, column 29 (offset: 28))",
		"RETURN 1 2":                        "Invalid input '2': expected an expression, 'FOREACH', ',', 'AS', 'ORDER BY', <clauses 2> or <EOF> (line 1, column 10 (offset: 9))",
		"RETURN 1 AS":                       "Invalid input '': expected an identifier (line 1, column 12 (offset: 11))",
		"RETURN 1 AS a b":                   "Invalid input 'b': expected 'FOREACH', ',', 'ORDER BY', <clauses 2> or <EOF> (line 1, column 15 (offset: 14))",
		"MATCH":                             "Invalid input '': expected a graph pattern, 'DIFFERENT' or 'REPEATABLE' (line 1, column 6 (offset: 5))",
		"MATCH (n":                          "Invalid input '': expected a graph pattern, a parameter, ')', ':', 'IS', 'WHERE' or '{' (line 1, column 9 (offset: 8))",
		"MATCH (n) RETRUN n":                "Invalid input 'RETRUN': expected a graph pattern, 'FOREACH', ',', 'ORDER BY', <clauses 3> or <EOF> (line 1, column 11 (offset: 10))",
		"MATCH (n) WHERE RETURN n":          "Invalid input 'n': expected an expression, 'FOREACH', 'ORDER BY', <clauses 2> or <EOF> (line 1, column 24 (offset: 23))",
		"MATCH (n) WHERE n.a = RETURN n":    "Invalid input 'n': expected an expression, 'FOREACH', 'ORDER BY', <clauses 2> or <EOF> (line 1, column 30 (offset: 29))",
		"MATCH (n) WHERE n.a == 1 RETURN n": "Invalid input '=': expected an expression (line 1, column 22 (offset: 21))",
		"MATCH (n) RETURN n LIMIT":          "Invalid input '': expected an expression (line 1, column 25 (offset: 24))",
		"MATCH (n:) RETURN n":               "Invalid input ')': expected a node label/relationship type name, '$', '%' or '(' (line 1, column 10 (offset: 9))",
		"MATCH (n {a: 1) RETURN n":          "Invalid input ')': expected an expression, ',' or '}' (line 1, column 15 (offset: 14))",
		"MATCH (n {a 1}) RETURN n":          "Invalid input '1': expected ':' (line 1, column 13 (offset: 12))",
		"MATCH (n {a: 1, }) RETURN n":       "Invalid input '}': expected an identifier (line 1, column 17 (offset: 16))",
		"MATCH (n)-[r]-> RETURN n":          "Invalid input 'RETURN': expected '(' (line 1, column 17 (offset: 16))",
		"MATCH (n)-[r->(m) RETURN n":        "Invalid input '-': expected a parameter, '*', ':', 'IS', 'WHERE', ']' or '{' (line 1, column 13 (offset: 12))",
		"MATCH (n)-r->(m) RETURN n":         "Invalid input 'r': expected '-' (line 1, column 11 (offset: 10))",
		"MATCH (n)->(m) RETURN n":           "Invalid input '>': expected '-' (line 1, column 11 (offset: 10))",
		"MATCH (n) RETURN n,":               "Invalid input '': expected an expression (line 1, column 20 (offset: 19))",
		"MATCH (n) RETURN n ORDER n.a":      "Invalid input 'n': expected 'BY' (line 1, column 26 (offset: 25))",
		"MATCH (n) RETURN n ORDER BY":       "Invalid input '': expected an expression (line 1, column 28 (offset: 27))",
		"RETURN [1, 2":                      "Invalid input '': expected an expression, ',' or ']' (line 1, column 13 (offset: 12))",
		"RETURN [1, 2,]":                    "Invalid input ']': expected an expression (line 1, column 14 (offset: 13))",
		"RETURN {a: 1":                      "Invalid input '': expected an expression, ',' or '}' (line 1, column 13 (offset: 12))",
		"RETURN {1: 2}":                     "Invalid input '1': expected an identifier or '}' (line 1, column 9 (offset: 8))",
		"RETURN (1":                         "Invalid input '': expected an expression or ')' (line 1, column 10 (offset: 9))",
		"RETURN 1)":                         "Invalid input ')': expected an expression, 'FOREACH', ',', 'AS', 'ORDER BY', <clauses 2> or <EOF> (line 1, column 9 (offset: 8))",
		"MATCH (n) SET n.a 1":               "Invalid input '1': expected an expression, '.' or '=' (line 1, column 19 (offset: 18))",
		"MATCH (n) SET":                     "Invalid input '': expected an expression (line 1, column 14 (offset: 13))",
		"MATCH (n) DELETE":                  "Invalid input '': expected an expression (line 1, column 17 (offset: 16))",
		"CREATE n":                          "Invalid input '': expected a graph pattern (line 1, column 9 (offset: 8))",
		"MERGE":                             "Invalid input '': expected a graph pattern (line 1, column 6 (offset: 5))",
		"MERGE (n) ON SET n.a = 1":          "Invalid input 'SET': expected 'CREATE' or 'MATCH' (line 1, column 14 (offset: 13))",
		"UNWIND [1]":                        "Invalid input '': expected an expression or 'AS' (line 1, column 11 (offset: 10))",
		"UNWIND [1] AS":                     "Invalid input '': expected an identifier (line 1, column 14 (offset: 13))",
		"UNWIND [1] x RETURN x":             "Invalid input 'x': expected an expression or 'AS' (line 1, column 12 (offset: 11))",
		"CALL":                              "Invalid input '': expected an identifier, '(' or '{' (line 1, column 5 (offset: 4))",
		"CALL {":                            "Invalid input '': expected 'FOREACH', 'ORDER BY', <clauses 4> (line 1, column 7 (offset: 6))",
		"CALL db.labels( YIELD label":       "Invalid input 'label': expected an expression, ')' or ',' (line 1, column 23 (offset: 22))",
		"CALL db.labels() YIELD":            "Invalid input '': expected an identifier or '*' (line 1, column 23 (offset: 22))",
		"FOREACH (x IN [1] CREATE (n))":     "Invalid input 'CREATE': expected an expression or '|' (line 1, column 19 (offset: 18))",
		"RETURN 1 UNION":                    "Invalid input '': expected 'FOREACH', 'ORDER BY', <clauses 4> (line 1, column 15 (offset: 14))",
		"RETURN 1;; RETURN 2":               "Invalid input ';': expected 'FOREACH', 'ALTER', 'ORDER BY', <clauses 5> or <EOF> (line 1, column 10 (offset: 9))",
		"MATCH (n) WHERE n.name STARTS 'a' RETURN n": "Invalid input ''a'': expected 'WITH' (line 1, column 31 (offset: 30))",
		"MATCH (n) WHERE n.name IS RETURN n":         "Invalid input 'n': expected an expression, 'FOREACH', 'ORDER BY', <clauses 2> or <EOF> (line 1, column 34 (offset: 33))",
		"RETURN n.":                                  "Invalid input '': expected an identifier (line 1, column 10 (offset: 9))",
		"RETURN $":                                   "Invalid input '': expected an identifier or an integer value (line 1, column 9 (offset: 8))",
		"RETURN toUpper('a' 'b')":                    "Invalid input ''b'': expected an expression, ')' or ',' (line 1, column 20 (offset: 19))",
		"RETURN 1 ++ ":                               "Invalid input '': expected an expression (line 1, column 13 (offset: 12))",
		"RETURN `abc":                                "Invalid input '`': expected an expression, '*' or 'DISTINCT' (line 1, column 8 (offset: 7))",
		"RETURN #":                                   "Invalid input '#': expected an expression, '*' or 'DISTINCT' (line 1, column 8 (offset: 7))",
		"RETURN 1 @ 2":                               "Invalid input '@': expected an expression, 'FOREACH', ',', 'AS', 'ORDER BY', <clauses 2> or <EOF> (line 1, column 10 (offset: 9))",
		"RETURN 1.":                                  "Invalid input '': expected an identifier (line 1, column 10 (offset: 9))",
		"LOAD CSV 'x' AS l RETURN l":                 "Invalid input ''x'': expected 'FROM' or 'WITH HEADERS' (line 1, column 10 (offset: 9))",
		"LOAD CSV FROM 'x' RETURN 1":                 "Invalid input 'RETURN': expected an expression or 'AS' (line 1, column 19 (offset: 18))",
		"MATCH p = RETURN p":                         "Invalid input 'RETURN': expected '(', 'allShortestPaths' or 'shortestPath' (line 1, column 11 (offset: 10))",
		"MATCH (a)-[*1..x]->(b) RETURN a":            "Invalid input 'x': expected a parameter, 'WHERE', ']', '{' or an integer value (line 1, column 16 (offset: 15))",
		"MATCH (a)-[:]->(b) RETURN a":                "Invalid input ']': expected a node label/relationship type name, '$', '%' or '(' (line 1, column 13 (offset: 12))",
		"REMOVE":                                     "Invalid input '': expected an expression (line 1, column 7 (offset: 6))",
		"SKIP":                                       "Invalid input '': expected an expression (line 1, column 5 (offset: 4))",
		"RETURN 1 +  \n":                             "Invalid input '': expected an expression (line 2, column 1 (offset: 13))",
		"RETURN\n":                                   "Invalid input '': expected an expression, '*' or 'DISTINCT' (line 2, column 1 (offset: 7))",
		"MATCH (n)\n  RETURN n n\n":                  "Invalid input 'n': expected an expression, 'FOREACH', ',', 'AS', 'ORDER BY', <clauses 2> or <EOF> (line 2, column 12 (offset: 21))",
		"MATCH (é) RETURN 'é' é":                     "Invalid input 'é': expected an expression, 'FOREACH', ',', 'AS', 'ORDER BY', <clauses 2> or <EOF> (line 1, column 22 (offset: 21))",
		"RETURN '😀' 1":                               "Invalid input '1': expected an expression, 'FOREACH', ',', 'AS', 'ORDER BY', <clauses 2> or <EOF> (line 1, column 13 (offset: 12))",
		"EXPLAIN RETURN 1 2":                         "Invalid input '2': expected an expression, 'FOREACH', ',', 'AS', 'ORDER BY', <clauses 2> or <EOF> (line 1, column 18 (offset: 17))",
		"CYPHER 5 RETURN 1 2":                        "Invalid input '2': expected an expression, 'FOREACH', ',', 'AS', 'ORDER BY', <clauses 2> or <EOF> (line 1, column 19 (offset: 18))",
		"/* c */ RETURN 1 2":                         "Invalid input '2': expected an expression, 'FOREACH', ',', 'AS', 'ORDER BY', <clauses 2> or <EOF> (line 1, column 18 (offset: 17))",
		"RETURN 1 2 // c":                            "Invalid input '2': expected an expression, 'FOREACH', ',', 'AS', 'ORDER BY', <clauses 2> or <EOF> (line 1, column 10 (offset: 9))",
		"CYPHER 25 RETURN":                           "Invalid input '': expected an expression, '*', 'ALL' or 'DISTINCT' (line 1, column 17 (offset: 16))",
		"CYPHER 25 RETURN 1 AS a b":                  "Invalid input 'b': expected ',', 'GROUP BY', 'ORDER BY', <clauses 6> or <EOF> (line 1, column 25 (offset: 24))",
		"CYPHER 25 MATCH (n) RETRUN n":               "Invalid input 'RETRUN': expected a graph pattern, ',', 'ORDER BY', <clauses 7> or <EOF> (line 1, column 21 (offset: 20))",
		"CYPHER 25 FOO":                              "Invalid input 'FOO': expected 'ALTER', 'ORDER BY', <clauses 8> or '{' (line 1, column 11 (offset: 10))",
		"CYPHER 25 RETURN 1 AS":                      "Invalid input '': expected a variable name (line 1, column 22 (offset: 21))",
		"CYPHER 25 CALL {":                           "Invalid input '': expected 'ORDER BY', <clauses 9> or '{' (line 1, column 17 (offset: 16))",
		"CYPHER 25 RETURN 1 UNION":                   "Invalid input '': expected 'ORDER BY', <clauses 10> or '{' (line 1, column 25 (offset: 24))",
		"CYPHER 25 MATCH (n)-r->(m) RETURN n":        "Invalid input 'r': expected '-' or '[' (line 1, column 21 (offset: 20))",
	} {
		_, err := Parse(query)
		if err == nil {
			t.Errorf("%q: no error", query)
			continue
		}
		place, _ := ErrorPlace(err, query)
		place, _, _ = strings.Cut(place, "\n")
		if got, want := strings.TrimPrefix(err.Error(), "cypher: ")+place, clauses.Replace(want); got != want {
			t.Errorf("%q:\n got %s\nwant %s", query, got, want)
		}
	}
}

func TestSyntaxErrorsShowTheLine(t *testing.T) {
	for query, want := range map[string]string{
		"RETURN 1 +":                "(line 1, column 11 (offset: 10))\n\"RETURN 1 +\"\n           ^",
		"RETURN 1 ++ ":              "(line 1, column 13 (offset: 12))\n\"RETURN 1 ++\"\n             ^",
		"RETURN 1 +  \n":            "(line 2, column 1 (offset: 13))\n\"RETURN 1 +\"\n             ^",
		"RETURN\n":                  "(line 2, column 1 (offset: 7))\n\"RETURN\"\n       ^",
		"MATCH (n)\n  RETURN n n\n": "(line 2, column 12 (offset: 21))\n\"  RETURN n n\"\n            ^",
		"RETURN '😀' 1":              "(line 1, column 13 (offset: 12))\n\"RETURN '😀' 1\"\n             ^",
	} {
		_, err := Parse(query)
		place, _ := ErrorPlace(err, query)
		if got := strings.TrimSpace(place); got != want {
			t.Errorf("%q:\n got %q\nwant %q", query, got, want)
		}
	}
}
