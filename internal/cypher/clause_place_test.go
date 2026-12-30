package cypher

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// The errors were observed on Neo4j 2026.11.
func TestClausesInTheWrongPlace(t *testing.T) {
	conclude := func(clause string) string {
		return "Query cannot conclude with " + clause + " (must be a RETURN clause, a FINISH clause, an update clause, a unit subquery call, or a procedure call with no YIELD)."
	}
	const only = " can only be used at the end of the query."
	for _, tc := range []struct {
		query, message, code string
		offset               int
	}{
		{"MATCH (n)", conclude("MATCH"), "42N71", 0},
		{"MATCH (n) WITH n MATCH (n)", conclude("MATCH"), "42N71", 17},
		{"MATCH (n) OPTIONAL MATCH (m)", conclude("MATCH"), "42N71", 10},
		{"MATCH (n) WITH n WHERE n.a = 1", conclude("WITH"), "42N71", 10},
		{"MATCH (n) CALL { WITH n MATCH (m) } RETURN 1", conclude("MATCH"), "42N71", 24},
		{"MATCH (n) CALL (n) { RETURN n AS m }", conclude("CALL"), "42N71", 10},
		{"RETURN 1 AS a UNION UNWIND [1] AS a", conclude("UNWIND"), "42N71", 20},
		{"CREATE (n) CALL db.labels() YIELD label", "Query cannot conclude with CALL together with YIELD", "42N71", 11},
		{"RETURN 1 MATCH (n) RETURN n", "RETURN" + only, "42I38", 0},
		{"MATCH (n) RETURN 1 RETURN 1", "RETURN" + only, "42I38", 10},
		{"MATCH (n) FINISH CREATE (m)", "FINISH" + only, "42I38", 10},
		{"RETURN 1 FINISH", "RETURN" + only, "42I38", 0},
		{"MATCH (n) CREATE (m) MATCH (z) RETURN z", "WITH is required between CREATE and MATCH", "42N24", 21},
		{"INSERT (m) MATCH (z) RETURN z", "WITH is required between INSERT and MATCH", "42N24", 11},
		{"MERGE (n) ON CREATE SET n.a = 1 LOAD CSV FROM 'a' AS l RETURN l", "WITH is required between MERGE and LOAD CSV", "42N24", 32},
		{"FOREACH (x IN [1] | RETURN x)", "Invalid use of RETURN inside FOREACH", "42I01", 20},
		{"FOREACH (x IN [1] | CREATE () RETURN 1)", "Invalid use of RETURN inside FOREACH", "42I01", 30},
		{"FOREACH (x IN [1] | FOREACH (y IN [1] | OPTIONAL MATCH (n)))", "Invalid use of MATCH inside FOREACH", "42I01", 40},
		{"FOREACH (x IN [1] | CALL { RETURN 1 AS b })", "Invalid use of CALL inside FOREACH", "42I01", 20},
	} {
		query, err := Parse(tc.query)
		if err == nil {
			err = AnalyzeQuery(query)
		}
		if err == nil {
			_, err = Exec(fixture(t), query)
		}
		if err == nil || err.Error() != "cypher: "+tc.message {
			t.Errorf("%s: %v, want %s", tc.query, err, tc.message)
			continue
		}
		status := gqlstatus.Of(err)
		if status == nil || status.Cause == nil || status.Cause.Code != tc.code {
			t.Errorf("%s: status %+v, want %s", tc.query, status, tc.code)
		}
		if place, _ := ErrorPlace(err, tc.query); !strings.Contains(place, fmt.Sprintf("(offset: %d)", tc.offset)) {
			t.Errorf("%s: place %q, want %d", tc.query, place, tc.offset)
		}
	}
}
