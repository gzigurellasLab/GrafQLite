package cypher

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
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

func TestErrorsOfUnknownNamesSayWhereTheyAre(t *testing.T) {
	for _, tc := range []struct {
		query, name string
		offset      int
	}{
		{"MATCH (n) WITH n AS b RETURN n", "n", 29},
		{"MATCH (n) RETURN m", "m", 17},
		{"MATCH (n) WHERE m.x = 1 RETURN n", "m", 16},
		{"MATCH (n) WHERE m:A RETURN n", "m", 16},
		{"MATCH (n) RETURN n.a + `m x`.b", "m x", 23},
		{"MATCH (n) CALL (m) { RETURN 1 AS z } RETURN n", "m", 16},
		{"MATCH (n) CALL { WITH m RETURN 1 AS z } RETURN n", "m", 22},
		{"MATCH (n) WITH n.a AS a ORDER BY m RETURN a", "m", 33},
		{"MATCH (n) DELETE m", "m", 17},
		{"MATCH (n) REMOVE m.x", "m", 17},
		{"MATCH (n) SET m = {a: 1}", "m", 14},
		{"MATCH (n) SET m:A", "m", 14},
		{"MATCH (n) MERGE (a {x: m})", "m", 23},
		{"MATCH (n) WHERE EXISTS { MATCH (n)-->(k) WHERE q.a = 1 } RETURN n", "q", 47},
		{"RETURN [x IN [1] | x] + x", "x", 24},
		{"RETURN reduce(s = 0, x IN [1] | s + y)", "y", 36},
		{"UNWIND l AS x RETURN x", "l", 7},
		{"MATCH (n) RETURN n{.a, m}", "m", 23},
		{"MATCH (n) RETURN m.a AS a, count(q)", "m", 17},
		{"MATCH (n) RETURN 1 UNION RETURN n AS `1`", "n", 32},
		{"MATCH (n) RETURN foo(m)", "foo", 17},
		{"RETURN a.b.c(1)", "a.b.c", 7},
		{"RETURN Foo(1) + foo(2)", "Foo", 7},
		{"RETURN toString(foo(1))", "foo", 16},
		{"RETURN 1 AS foo ORDER BY foo(foo)", "foo", 25},
	} {
		err := AnalyzeQuery(mustParse(t, tc.query))
		variable, function := fmt.Sprintf("Variable `%s` not defined", tc.name), fmt.Sprintf("Unknown function '%s'", tc.name)
		if err == nil || err.Error() != "cypher: "+variable && err.Error() != "cypher: "+function {
			t.Errorf("%s: %v", tc.query, err)
			continue
		}
		place, _ := ErrorPlace(err, tc.query)
		if want := fmt.Sprintf("(line 1, column %d (offset: %d))", tc.offset+1, tc.offset); !strings.Contains(place, want) {
			t.Errorf("%s: place %q, want %s", tc.query, place, want)
		}
		code := "42N62"
		if err.Error() == "cypher: "+function {
			code = "42N48"
		}
		if status := gqlstatus.Of(err); status == nil || status.Cause == nil || status.Cause.Code != code {
			t.Errorf("%s: status %v, want the cause %s", tc.query, status, code)
		}
	}
}

// The queries with CYPHER 25 have the positions of Neo4j 2026.11, the others
// those of 5.26.
func TestErrorsOfResultColumnsSayWhereTheyAre(t *testing.T) {
	const (
		same    = "Multiple result columns with the same name are not supported"
		unnamed = "Expression in WITH must be aliased (use AS)"
		star    = "RETURN * is not allowed when there are no variables in scope"
	)
	for _, tc := range []struct {
		query, message, code string
		offset               int
	}{
		{"RETURN 1 AS x, 3, 2 AS x", same, "42N38", 7},
		{"RETURN 0 AS y, 1 AS x, 3, 2 AS x", same, "42N38", 15},
		{"WITH 0 AS b, 1 AS a, 2 AS a RETURN a", same, "42N38", 13},
		{"MATCH (n) RETURN 0 AS z, n, n", same, "42N38", 25},
		{"CYPHER 25 RETURN 1, 1", same, "42N38", 20},
		{"CYPHER 25 RETURN 0 AS y, 1 AS x, 3, 2 AS x", same, "42N38", 41},
		{"MATCH (n) WITH n.a RETURN 1", unnamed, "42N21", 15},
		{"MATCH (n) WITH DISTINCT *, 1 RETURN 1", unnamed, "42N21", 27},
		{"MATCH (n) WITH 1 AS a, n.a + 1 RETURN 1", unnamed, "42N21", 23},
		{"RETURN *", star, "42I37", 0},
		{"MATCH () RETURN DISTINCT  *, 1 AS a", star, "42I37", 9},
	} {
		err := AnalyzeQuery(mustParse(t, tc.query))
		if err == nil || err.Error() != "cypher: "+tc.message {
			t.Errorf("%s: %v", tc.query, err)
			continue
		}
		place, _ := ErrorPlace(err, tc.query)
		if want := fmt.Sprintf("(line 1, column %d (offset: %d))", tc.offset+1, tc.offset); !strings.Contains(place, want) {
			t.Errorf("%s: place %q, want %s", tc.query, place, want)
		}
		if status := gqlstatus.Of(err); status == nil || status.Cause == nil || status.Cause.Code != tc.code {
			t.Errorf("%s: status %v, want the cause %s", tc.query, status, tc.code)
		}
	}
}

func TestErrorsOfLimitAndSkipSayWhatIsWrong(t *testing.T) {
	const (
		number   = "Invalid input. '%s' is not a valid value. Must be a non-negative integer."
		variable = "It is not allowed to refer to variables in LIMIT, so that the value for LIMIT can be statically calculated."
	)
	for _, tc := range []struct {
		query         string
		parameter     any
		message       string
		offset        int
		status, cause string
	}{
		{"RETURN 1 LIMIT -1", nil, fmt.Sprintf(number, "-1"), 15, "42001", "42N31"},
		{"RETURN 1 SKIP 1.5", nil, fmt.Sprintf(number, "1.5"), 14, "42001", "42N31"},
		{"RETURN 1 LIMIT 'a'", nil, fmt.Sprintf(number, "a"), 15, "42001", "42N31"},
		{"RETURN 1 LIMIT null", nil, fmt.Sprintf(number, "NULL"), 15, "42001", "42N31"},
		{"RETURN 1 LIMIT true", nil, fmt.Sprintf(number, "true"), 15, "42001", "42N31"},
		{"RETURN 1 LIMIT [1]", nil, "Type mismatch: expected Integer but was List<Integer>", 15, "42001", "22NB1"},
		{"RETURN 1 AS x LIMIT x", nil, variable, 20, "42001", "42N28"},
		{"MATCH (n) RETURN n LIMIT n.a", nil, variable, 25, "42001", "42N28"},
		{"MATCH (n) RETURN n LIMIT count(n)", nil, variable, 31, "42001", "42N28"},
		{"UNWIND [1] AS x WITH x LIMIT x RETURN x", nil, variable, 29, "42001", "42N28"},
		{"RETURN 1 LIMIT size([1]) + q", nil, variable, 27, "42001", "42N28"},
		{"RETURN 1 LIMIT $p", int64(-1), "LIMIT: " + fmt.Sprintf(number, "-1"), -1, "22003", "22N03"},
		{"RETURN 1 SKIP $p", 1.5, "SKIP: " + fmt.Sprintf(number, "1.5"), -1, "22003", "22N03"},
		{"RETURN 1 LIMIT $p", "a", "Type mismatch for parameter 'p': expected Integer but was String", 15, "22G03", "22N27"},
	} {
		_, err := ExecParams(graph.New(), mustParse(t, tc.query), Params{"p": tc.parameter})
		if err == nil || err.Error() != "cypher: "+tc.message {
			t.Errorf("%s: %v", tc.query, err)
			continue
		}
		place, _ := ErrorPlace(err, tc.query)
		if want := fmt.Sprintf("(line 1, column %d (offset: %d))", tc.offset+1, tc.offset); tc.offset >= 0 && !strings.Contains(place, want) || tc.offset < 0 && place != "" {
			t.Errorf("%s: place %q, want %s", tc.query, place, want)
		}
		if status := gqlstatus.Of(err); status == nil || status.Code != tc.status || status.Cause == nil || status.Cause.Code != tc.cause {
			t.Errorf("%s: status %v, want %s with the cause %s", tc.query, status, tc.status, tc.cause)
		}
	}
}

// A subquery has one value of an imported variable for each of its runs.
func TestSubqueriesLimitRowsByImportedVariables(t *testing.T) {
	const query = "UNWIND [1, 2] AS n CALL (n) { UNWIND [1, 2, 3] AS x RETURN x LIMIT n } RETURN n, x"
	result, err := Exec(graph.New(), mustParse(t, query))
	if want := [][]any{{int64(1), int64(1)}, {int64(2), int64(1)}, {int64(2), int64(2)}}; err != nil || !reflect.DeepEqual(result.Rows, want) {
		t.Errorf("got %v (%v), want %v", result, err, want)
	}
	result, err = Exec(graph.New(), mustParse(t, "UNWIND [1, 2] AS n CALL (n) { MATCH (x:Nope) RETURN x LIMIT n } RETURN n, x"))
	if err != nil || len(result.Rows) != 0 {
		t.Errorf("without rows: got %v (%v)", result, err)
	}
}

func TestErrorsOfProcedureCallsSayWhatIsWrong(t *testing.T) {
	const (
		missing  = "There is no procedure with the name `a.nope` registered for this database instance. Please ensure you've spelled the procedure name correctly and that the procedure is properly deployed."
		implicit = "Procedure call inside a query does not support naming results implicitly (name explicitly using `YIELD` instead)"
	)
	for _, tc := range []struct {
		query, message, cause string
		offset                int
	}{
		{"CALL a.nope()", missing, "42N08", -1},
		{"CALL db.labels() YIELD label AS a, nope AS b RETURN 1", "Unknown procedure output: `nope`", "42N50", 35},
		{"CALL db.labels() YIELD label, label RETURN 1", "Variable `label` already declared", "42N59", 30},
		{"WITH 1 AS a CALL db.labels() YIELD label AS a RETURN a", "Variable `a` already declared", "42N59", 44},
		{"MATCH (n) CALL db.labels RETURN 1", "Procedure call is missing parentheses: db.labels", "42N36", 10},
		{"MATCH (n) CALL db.labels() RETURN 1", implicit, "42N25", 10},
		{"CALL db.index.fulltext.queryNodes('a', 'b') YIELD x RETURN 1", "Unknown procedure output: `x`", "42N50", 50},
		{"CALL db.labels() YIELD * RETURN label", "Cannot use `YIELD *` outside standalone call", "42I43", 0},
	} {
		err := AnalyzeQuery(mustParse(t, tc.query))
		if err == nil || err.Error() != "cypher: "+tc.message {
			t.Errorf("%s: %v", tc.query, err)
			continue
		}
		place, _ := ErrorPlace(err, tc.query)
		if want := fmt.Sprintf("(line 1, column %d (offset: %d))", tc.offset+1, tc.offset); tc.offset >= 0 && !strings.Contains(place, want) || tc.offset < 0 && place != "" {
			t.Errorf("%s: place %q, want %s", tc.query, place, want)
		}
		if status := gqlstatus.Of(err); status == nil || status.Cause == nil || status.Cause.Code != tc.cause {
			t.Errorf("%s: status %v, want the cause %s", tc.query, status, tc.cause)
		}
	}
}
