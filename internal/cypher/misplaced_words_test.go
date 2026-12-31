package cypher

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestErrorsOfMisplacedWords(t *testing.T) {
	const (
		conclude = "Query cannot conclude with %s (must be a RETURN clause, a FINISH clause, an update clause, a unit subquery call, or a procedure call with no YIELD)."
		zero     = "A quantifier for a path pattern must not be limited by 0."
		bounds   = "A quantifier for a path pattern must not have a lower bound which exceeds its upper bound.\nIn this case, the lower bound 2 is greater than the upper bound 1."
		integer  = "Invalid input '%s': expected ',' or an integer value"
		clauses  = "'ORDER BY', 'CALL', 'CREATE', 'LOAD CSV', 'DELETE', 'DETACH', 'FILTER', 'FINISH', 'FOR', 'FOREACH', 'INSERT', 'LET', 'LIMIT', 'MATCH', 'MERGE', 'NEXT', " +
			"'NODETACH', 'OFFSET', 'OPTIONAL', 'REMOVE', 'RETURN', 'SET', 'SHOW', 'SKIP', 'TERMINATE', 'UNION', 'UNWIND', 'USE', 'WITH' or <EOF>"
	)
	for _, tc := range []struct {
		query, message string
		offset         int
		cause          string
	}{
		{"CYPHER 25 MATCH (n) ORDER BY n SKIP 1", fmt.Sprintf(conclude, "ORDER BY"), 20, "42N71"},
		{"CYPHER 25 MATCH (n) SKIP 1 LIMIT 1", fmt.Sprintf(conclude, "SKIP"), 20, "42N71"},
		{"CYPHER 25 MATCH (n) OFFSET 1", fmt.Sprintf(conclude, "OFFSET"), 20, "42N71"},
		{"CYPHER 25 MATCH (n) LIMIT 1", fmt.Sprintf(conclude, "LIMIT"), 20, "42N71"},
		{"MATCH ((a)-->(b)){0} RETURN 1", zero, 17, "42N31"},
		{"MATCH (a)-->{1,0}(b) RETURN 1", zero, 12, "42N31"},
		{"MATCH ((a)-->(b)){2,1} RETURN 1", bounds, 17, "42I17"},
		{"MATCH (x), p = ((a:A {k:1})-[]->(b) WHERE a.k=2){0,3} ((c)--(d))* RETURN 1", "A top-level path pattern in a `MATCH` clause must be written such that " +
			"it always evaluates to at least one node pattern.\nIn this case, `((a:A {k: 1})-->(b) WHERE a.k = 2){0} ((c)--(d)){0}` would result in an empty pattern.", 15, "42N64"},
		{"MATCH ((a)-->(b)){} RETURN 1", fmt.Sprintf(integer, "}"), 18, "42I06"},
		{"MATCH ((a)-->(b)){-1} RETURN 1", fmt.Sprintf(integer, "-"), 18, "42I06"},
		{"MATCH ((a)-->(b)){1.5} RETURN 1", fmt.Sprintf(integer, "1.5"), 18, "42I06"},
		{"RETURN any(x IN [1])", "any(...) requires a WHERE predicate", 7, "42N70"},
		{"RETURN 1 + all(x IN [1])", "all(...) requires a WHERE predicate", 11, "42N70"},
		{"RETURN any(x IN [1] | x)", "Invalid input '|': expected an expression", 20, "42I06"},
		{"MATCH (n) WHERE true WHERE true RETURN n", "Invalid input 'WHERE': expected an expression", 21, "42I06"},
		{"CYPHER 25 FILTER true WHERE true RETURN 1", "Invalid input 'WHERE': expected an expression", 22, "42I06"},
		{"CYPHER 25 UNWIND [1] AS x WHERE x = 1", "Invalid input 'WHERE': expected " + clauses, 26, "42I06"},
	} {
		q, err := Parse(tc.query)
		if err == nil {
			err = AnalyzeQuery(q)
		}
		if err == nil || strings.TrimPrefix(err.Error(), "cypher: ") != tc.message {
			t.Errorf("%s: %v", tc.query, err)
			continue
		}
		place, _ := ErrorPlace(err, tc.query)
		if want := fmt.Sprintf("(line 1, column %d (offset: %d))", tc.offset+1, tc.offset); !strings.Contains(place, want) {
			t.Errorf("%s: place %q, want %s", tc.query, place, want)
		}
		if status := gqlstatus.Of(err); status == nil || status.Cause == nil || status.Cause.Code != tc.cause {
			t.Errorf("%s: status %v, want the cause %s", tc.query, status, tc.cause)
		}
	}
}

// In Cypher 25, this ALL is the opposite of DISTINCT.
func TestReturnAllOfExpressionInParentheses(t *testing.T) {
	if got := run(t, graph.New(), "CYPHER 25 WITH 1 AS x RETURN all(x IN [2])").Rows; fmt.Sprint(got) != "[[false]]" {
		t.Errorf("got %v", got)
	}
}
