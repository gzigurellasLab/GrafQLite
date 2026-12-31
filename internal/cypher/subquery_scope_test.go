package cypher

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// The errors were observed on Neo4j 2026.11.
func TestWrongVariablesOfCallSubqueries(t *testing.T) {
	const (
		importing = "Importing WITH should consist only of simple references to outside variables. "
		aliasing  = importing + "Aliasing or expressions are not supported."
		shadowing = "The variable `n` is shadowing a variable with the same name from the outer scope and needs to be renamed"
		outer     = "Variable `n` already declared in outer scope"
	)
	for _, tc := range []struct {
		query, message, code string
		offset               int
	}{
		{"MATCH (n) CALL { WITH n, 1 + 2 AS c WHERE n.a = 1 RETURN 1 AS b } RETURN b", aliasing, "42I28", 17},
		{"MATCH (n) CALL { WITH n AS m RETURN 1 AS b } RETURN b", aliasing, "42I28", 17},
		{"MATCH (n) CALL { WITH DISTINCT n RETURN 1 AS b } RETURN b", importing + "DISTINCT is not allowed.", "42I28", 17},
		{"MATCH (n) CALL { WITH n WHERE n.a = 1 RETURN 1 AS b } RETURN b", importing + "WHERE is not allowed.", "42I28", 17},
		{"MATCH (n) CALL { WITH * ORDER BY n.a LIMIT 1 RETURN 1 AS b } RETURN b", importing + "ORDER BY is not allowed.", "42I28", 17},
		{"MATCH (n) CALL { WITH n SKIP 1 LIMIT 1 RETURN 1 AS b } RETURN b", importing + "SKIP is not allowed.", "42I28", 17},
		{"MATCH (n) CALL { RETURN 1 AS b UNION WITH n LIMIT 1 RETURN 1 AS b } RETURN b", importing + "LIMIT is not allowed.", "42I28", 37},
		{"MATCH (n) CALL { WITH 1 AS c WHERE n.a = 1 RETURN 1 AS b } RETURN b", "Variable `n` not defined", "42N62", 35},

		{"MATCH (n) CALL { RETURN 1 AS b, 2 AS n } RETURN b", outer, "42N07", 37},
		{"MATCH (n) CALL { WITH n RETURN n } RETURN 1", outer, "42N07", 31},
		{"MATCH (n) CALL { RETURN 2 AS n UNION RETURN 3 AS n } RETURN 1", outer, "42N07", 31},
		{"MATCH (n) CALL (n) { WITH n.a AS z RETURN z AS n } RETURN 1", outer, "42N07", 47},

		{"MATCH (n) CALL (n) { WITH 2 AS n RETURN 1 AS b } RETURN b", shadowing, "42N07", 31},
		{"MATCH (n) CALL (*) { WITH 1 AS b, 2 AS n RETURN b } RETURN b", shadowing, "42N07", 39},
		{"MATCH (n) CALL (n) { UNWIND [1] AS n RETURN 1 AS b } RETURN b", shadowing, "42N07", 35},
		{"MATCH (n) CALL (n) { LOAD CSV FROM 'a' AS n RETURN 1 AS b } RETURN b", shadowing, "42N07", 42},
		{"CYPHER 25 MATCH (n) CALL (n) { FOR n IN [1] RETURN 1 AS b } RETURN b", shadowing, "42N07", 35},
		{"CYPHER 25 MATCH (n) CALL (n) { LET n = 1 RETURN 1 AS b } RETURN b", shadowing, "42N07", 35},
		{"MATCH (n) CALL (n) { CALL db.labels() YIELD label AS n RETURN 1 AS b } RETURN b", shadowing, "42N07", 53},
		{"MATCH (n) CALL (n) { CALL () { RETURN 1 AS n } RETURN 1 AS b } RETURN b", shadowing, "42N07", 43},
		{"MATCH (n) CALL (n) { MATCH n = ()-->() RETURN 1 AS b } RETURN b", shadowing, "42N07", 27},
		{"MATCH (n) CALL (n) { WITH 1 AS n, 2 AS n RETURN 1 AS b } RETURN b", "Multiple result columns with the same name are not supported", "42N38", 26},

		{"CYPHER 25 LET n = 1 LET n = 2 RETURN n", "Variable `n` already declared", "42N59", 24},
		{"CYPHER 25 LET n = 1, n = 2 RETURN n", "Multiple result columns with the same name are not supported", "42N38", 21},
		{"MATCH (n) CALL (*, n) { RETURN 1 AS b } RETURN b", "Invalid input ',': expected ')'", "42I06", 17},
		{"MATCH (n) CALL (1) { RETURN 1 AS b } RETURN b", "Invalid input '1': expected a variable name, ')' or '*'", "42I06", 16},
	} {
		query, err := Parse(tc.query)
		if err == nil {
			err = AnalyzeQuery(query)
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
