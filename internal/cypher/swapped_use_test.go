package cypher

import "testing"

// Another server gets the text of a subquery, without its USE.
func TestSourceOfSubqueryStartsWithUse(t *testing.T) {
	for _, test := range []struct {
		query string
		want  []string
	}{
		{"CALL { WITH x, y USE a.b MATCH (n) RETURN n } RETURN 1", []string{"USE a.b  WITH x, y MATCH (n) RETURN n"}},
		{"CALL {\n  WITH x // all\n  USE graph.byName(x) // here\n  RETURN 1 AS n\n} RETURN 1", []string{"USE graph.byName(x) // here\n   WITH x // all\n  RETURN 1 AS n"}},
		{"CALL { WITH x USE a RETURN 1 AS n UNION WITH x USE b RETURN 2 AS n } RETURN 1", []string{"USE a  WITH x RETURN 1 AS n", "USE b  WITH x RETURN 2 AS n"}},
		{"CALL { USE a WITH x RETURN 1 AS n } RETURN 1", []string{"USE a WITH x RETURN 1 AS n"}},
	} {
		call := mustParse(t, "WITH 1 AS x, 2 AS y "+test.query).Clauses[1].(SubqueryClause)
		parts := []SubqueryClause{call}
		if union, ok := subqueryUnion(call.Clauses); ok {
			parts = union.Parts()
		}
		for i, part := range parts {
			if _, ok := part.Clauses[0].(UseClause); !ok || part.Source != test.want[i] {
				t.Errorf("%s: a part is %q, want %q", test.query, part.Source, test.want[i])
			}
		}
	}
}
