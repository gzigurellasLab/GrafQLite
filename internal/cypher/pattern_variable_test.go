package cypher

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// The errors were observed on Neo4j 2026.11.
func TestVariablesThatAPatternCannotUse(t *testing.T) {
	conflict := func(name, actual, expected string) string {
		return fmt.Sprintf("Type mismatch: %s defined with conflicting type %s (expected %s)", name, actual, expected)
	}
	const declared = "Variable `%s` already declared"
	const modified = "Can't create node `a` with labels or properties here. The variable is already declared in this context"
	for _, tc := range []struct {
		query, message, code string
		offset               int
	}{
		{"WITH 1 AS n MATCH (n) RETURN n", conflict("n", "Integer", "Node"), "22N27", 19},
		{"MATCH (n) MATCH ()-[n]->() RETURN n", conflict("n", "Node", "Relationship"), "22N27", 20},
		{"MATCH ()-[r]->(r) RETURN r", conflict("r", "Relationship", "Node"), "22N27", 15},
		{"MATCH ()-[r*]->() MATCH (r) RETURN r", conflict("r", "List<Relationship>", "Node"), "22N27", 25},
		{"MATCH ()-[r*]->() MATCH ()-[r]->() RETURN r", conflict("r", "List<Relationship>", "Relationship"), "22N27", 28},
		{"MATCH (r)-[r*]->() RETURN r", conflict("r", "Node", "List<Relationship>"), "22N27", 11},
		{"WITH [1, 'a'] AS n MATCH (n) RETURN n", conflict("n", "List<T>", "Node"), "22N27", 26},
		{"MATCH (m) WITH count(m) AS n MATCH (n) RETURN n", conflict("n", "Integer", "Node"), "22N27", 36},
		{"MATCH (n) WHERE EXISTS { ()-[n]->() } RETURN n", conflict("n", "Node", "Relationship"), "22N27", 29},
		{"MATCH ((a)-->(b))+ MATCH (a) RETURN a", conflict("a", "List<Node>", "Node"), "22N27", 26},
		{"MATCH p = ()-->(), (p) RETURN p", conflict("p", "Path", "Node"), "22N27", 20},
		{"MATCH p = (a)-->(p) RETURN p", fmt.Sprintf(declared, "p"), "42N59", 6},
		{"MATCH p = (p)-->(p) RETURN p", fmt.Sprintf(declared, "p"), "42N59", 6},
		{"MATCH (p), p = ()-->() RETURN 1", fmt.Sprintf(declared, "p"), "42N59", 11},
		{"MATCH (n) CREATE (n)", fmt.Sprintf(declared, "n"), "42N59", 18},
		{"MATCH (n) MERGE (n {a: 1})", fmt.Sprintf(declared, "n"), "42N59", 17},
		{"WITH 1 AS n CREATE (n)", fmt.Sprintf(declared, "n"), "42N59", 20},
		{"MATCH ()-[r]->() CREATE (r)", fmt.Sprintf(declared, "r"), "42N59", 25},
		{"CREATE ()-[r:R]->(), ()-[r:R]->()", fmt.Sprintf(declared, "r"), "42N59", 25},
		{"MATCH (a) CREATE (a:B)-[:R]->()", modified, "42N78", 18},
		{"CREATE (a), (b)-[:R]->(a:B)", modified, "42N78", 23},
		{"MATCH (a) MERGE (a:B)-[:R]->()", modified, "42N78", 17},
		{"MATCH ((a)-->(b))+, (a) RETURN a", fmt.Sprintf(declared, "a"), "42N59", 21},
		{"MATCH (a) MATCH ((a)-->(b))+ RETURN a", fmt.Sprintf(declared, "a"), "42N59", 16},
		{"MATCH ((a)-->(b))+ ((a)-->(c))+ RETURN a", fmt.Sprintf(declared, "a"), "42N59", 19},
		{"MATCH (a) MATCH ((x)-[a]->(b))+ RETURN a", fmt.Sprintf(declared, "a"), "42N59", 16},
		{"MATCH (n) WHERE (n)-->(m) RETURN n", "PatternExpressions are not allowed to introduce new variables: 'm'.", "42N29", 23},
		{"MATCH (n) WHERE (n)-[r]->() RETURN n", "PatternExpressions are not allowed to introduce new variables: 'r'.", "42N29", 21},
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
