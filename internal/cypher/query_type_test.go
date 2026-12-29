package cypher

import "testing"

func TestQueryType(t *testing.T) {
	for _, test := range []struct {
		query   string
		columns bool
		want    string
	}{
		{"MATCH (n) RETURN n", true, "r"},
		{"CREATE (n) RETURN n", true, "rw"},
		{"CREATE (n)", false, "w"},
		{"UNWIND [1] AS i CALL (i) { CREATE (:A) }", false, "w"},
		{"EXPLAIN CREATE (n)", false, "w"},
		{"CREATE INDEX i FOR (n:A) ON (n.b)", false, "s"},
		{"EXPLAIN CREATE INDEX i FOR (n:A) ON (n.b)", false, "s"},
		{"CYPHER 5 DROP CONSTRAINT c", false, "s"},
		{"SHOW RANGE INDEXES YIELD name", true, "r"},
		{"SHOW ALL FUNCTIONS", true, "r"},
		{"// comment\nSHOW TRANSACTIONS;", true, "r"},
		{"SHOW USERS YIELD user", true, "s"},
		{"SHOW DATABASES", true, "s"},
		{"CREATE USER a SET PASSWORD 'indexes'", false, "s"},
		{"CALL dbms.components()", true, "s"},
		{"CALL { CALL dbms.components() YIELD name RETURN name } RETURN name", true, "s"},
		{"CALL db.labels()", true, "r"},
	} {
		if got := QueryType(test.query, test.columns); got != test.want {
			t.Errorf("QueryType(%q) = %q; want %q", test.query, got, test.want)
		}
	}
}
