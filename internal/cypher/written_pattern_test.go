package cypher

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// The errors were observed on Neo4j 2026.11.
func TestPatternsThatCannotBeCreated(t *testing.T) {
	const (
		single    = "A single relationship type must be specified for "
		none      = "Exactly one relationship type must be specified for CREATE. Did you forget to prefix your relationship type with a ':'?"
		types     = "Relationship type expressions in patterns are not allowed in a CREATE clause, but only in a MATCH clause"
		labels    = "Label expressions in patterns are not allowed in a CREATE clause, but only in a MATCH clause and in expressions"
		quantrf   = "Quantified path patterns cannot be used in a CREATE clause, but only in a MATCH clause."
		undefined = "Variable `zz` not defined"
	)
	for _, tc := range []struct {
		query, message, code string
		offset               int
	}{
		{"CREATE (a)-[:A|B]->(b)", single + "CREATE", "42I14", 10},
		{"CREATE (a)-[:$(['A', 'B'])]->(b)", single + "CREATE", "42I14", 10},
		{"CREATE (a)-[:A|$('B')]->(b)", "A single plain relationship type like `:A` must be specified for CREATE", "42I14", 10},
		{"MERGE (a)-[:A|B]-(b)", single + "MERGE", "42I14", 9},
		{"MATCH (n) CREATE (a)-[:A]->(b)-[]->(c)", none, "42I14", 30},
		{"CREATE (a)-[:$([])]->(b)", none, "42I14", 10},
		{"FOREACH (x IN [1] | CREATE (a)-[]->(b))", none, "42I14", 30},
		{"CREATE (a)-[]->(b {x: zz})", undefined, "42N62", 22},
		{"CREATE (a)<-[:A|B]->(b)", "Only directed relationships are supported in CREATE", "42I56", 10},
		{"INSERT (a)-[:A]-(b)", "Only directed relationships are supported in INSERT", "42I56", 10},
		{"CREATE (a)-[*]->(b)", "Variable length relationships cannot be used in CREATE", "42I41", 10},
		{"MERGE (a)-[:A*]->(b)", "Variable length relationships cannot be used in MERGE", "42I41", 9},
		{"CREATE (a)-[:A|B|C&D]->(b)", types, "42I35", 16},
		{"CREATE (a)-[:!A]->(b)", types, "42I35", 13},
		{"CREATE (a)-[:$any('A')|B]->(b)", "Dynamic types using `$any()` are not allowed in CREATE or MERGE.", "42I55", 13},
		{"CREATE (a)-[:A|B]->(b), (c:A|B)", labels, "42I30", 28},
		{"CREATE (a:(A|B)&C)", labels, "42I30", 15},
		{"CREATE (a:%)", labels, "42I30", 10},
		{"MERGE (a:$any(['A']))", "Dynamic labels using `$any()` are not allowed in CREATE or MERGE.", "42I55", 9},
		{"CREATE (a WHERE a.x = 1)", "Node pattern predicates are not allowed in a CREATE clause, but only in a MATCH clause or inside a pattern comprehension", "42I32", 20},
		{"MERGE (a)-[r:R WHERE r.x = 1]->()", "Relationship pattern predicates are not allowed in a MERGE clause, but only in a MATCH clause or inside a pattern comprehension", "42I32", 25},
		{"CREATE ((a)-[:R]->(b))+", quantrf, "42I04", 7},
		{"CREATE (x) ((a)-[r:R]->(b))* (c)", quantrf, "42I04", 11},
		{"CREATE (a)-[:R]->{2}(b)", quantrf, "42I04", 10},
		{"CREATE p = shortestPath((a)-[:R]->(b))", "shortestPath(...) cannot be used in a CREATE clause, but only in a MATCH clause.", "42I04", 11},
		{"MERGE p = ANY SHORTEST (a)-[:R]->(b)", "Path selectors such as `SHORTEST 1 PATHS` cannot be used in a MERGE clause, but only in a MATCH clause.", "42I04", 6},
		{"INSERT (a:A:B)", "Colon `:` conjunction is not allowed in INSERT. Use `CREATE` or conjunction with ampersand `&` instead.", "42I54", 11},
		{"INSERT (a WHERE a.x = 1)", "Invalid input 'WHERE': expected ')', ':', 'IS' or '{'", "42I06", 10},
		{"INSERT (a)-->(b)", "Invalid input '-': expected '['", "42I06", 11},
		{"INSERT (a)-[r]->(b)", "Invalid input ']': expected ':' or 'IS'", "42I06", 13},
		{"INSERT (a)-[]->(b)", "Invalid input ']': expected a variable name, ':' or 'IS'", "42I06", 12},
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

func TestPatternsInExpressionsOfACreatedPattern(t *testing.T) {
	g := fixture(t)
	for _, query := range []string{
		"MATCH (n:Person) CREATE (:Copy {friends: COUNT { (n)--(:Person|Other) }})",
		"MATCH (n:Person) CREATE (:Copy {names: [(n)-[:KNOWS|LIKES]-(m WHERE m.age > 1) | m.name]})",
		"CREATE (:Copy)-[:$(['A'])]->()",
		"CREATE (:$('A')&B)",
	} {
		run(t, g, query)
	}
}
