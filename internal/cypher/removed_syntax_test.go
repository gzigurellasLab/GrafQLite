package cypher

import (
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// Queries for old versions of Neo4j get an error that names the replacement.
func TestErrorsOfRemovedSyntax(t *testing.T) {
	const (
		periodic = "The PERIODIC COMMIT query hint is no longer supported. Please use CALL { ... } IN TRANSACTIONS instead. (line 1, column 7 (offset: 6))"
		btree    = "Index type BTREE is no longer supported for USING index hint. Use TEXT, RANGE or POINT instead. (line 1, column 17 (offset: 16))"
	)
	for _, test := range []struct{ query, want string }{
		{"USING PERIODIC COMMIT 100 LOAD CSV FROM 'a' AS l RETURN l", periodic},
		{"USING PERIODIC COMMIT LOAD CSV FROM 'a' AS l CREATE (n)", periodic},
		{"USING PERIODIC COMMIT", periodic},
		{"USING PERIODIC x", "Invalid input 'x': expected 'COMMIT' (line 1, column 16 (offset: 15))"},
		{"USING x", "Invalid input 'x': expected 'PERIODIC COMMIT' (line 1, column 7 (offset: 6))"},
		{"CYPHER 25 USING x", "Invalid input 'USING': expected 'ALTER', "},
		{"MATCH (n) USING BTREE INDEX n:A(x) WHERE n.x = 1 RETURN n", btree},
		{"MATCH (n) USING BTREE INDEX SEEK n:A(x) USING SCAN n:A RETURN n", btree},
		{"MATCH (n) USING BTREE INDEX n:A(x RETURN n", "Invalid input 'RETURN': expected ')' or ',' (line 1, column 35 (offset: 34))"},
		{"MATCH (n) USING BTREE x", "Invalid input 'x': expected 'INDEX' (line 1, column 23 (offset: 22))"},
		{"CYPHER 25 MATCH (n) USING BTREE INDEX n:A(x) RETURN n", "Invalid input 'BTREE': expected 'EXPAND', "},
		{"RETURN 1 + Distance(1, 2)", "'distance' has been replaced by 'point.distance' (line 1, column 12 (offset: 11))"},
	} {
		query, err := Parse(test.query)
		if err == nil {
			_, err = Exec(graph.New(), query)
		}
		if err == nil {
			t.Errorf("%s: no error", test.query)
			continue
		}
		place, _ := ErrorPlace(err, test.query)
		text := strings.TrimPrefix(err.Error(), "cypher: ") + place
		if !strings.HasPrefix(text, test.want) {
			t.Errorf("%s:\n got %s\nwant %s", test.query, text, test.want)
		}
	}
}
