package boltserver

import "testing"

// A count in a part with USE begins from the values that the part imports.
func TestCountsUseImportedNodes(t *testing.T) {
	run := compositeServer(t)
	run("new", "MATCH (n) CREATE (n)-[:R]->(:Movie {title: 'D'})")
	for _, test := range []struct{ title, part, want string }{
		{"Dune", "MATCH (x) RETURN count(x) AS n", "1"},
		{"Dune", "MATCH (x), (y) RETURN count(y) AS n", "2"},
		{"Dune", "MATCH (x)-->(y) RETURN count(y) AS n", "1"},
		{"D", "MATCH (x)-->(y) RETURN count(y) AS n", "0"},
		{"D", "MATCH (x)-->(y) RETURN count(y) AS n UNION USE films.new MATCH (x)<--(y) RETURN count(y) + 1 AS n", "0, 2"},
	} {
		query := "CALL () { USE films.new MATCH (x {title: '" + test.title + "'}) RETURN x } CALL (x) { USE films.new " + test.part + " } RETURN n"
		if got := run("films", query); got != test.want {
			t.Errorf("%s: %s, want %s", query, got, test.want)
		}
	}
}
