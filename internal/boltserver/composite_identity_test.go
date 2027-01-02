package boltserver

import "testing"

// Nodes of two databases are different, also if their databases give them the
// same number and they look the same.
func TestNodesOfDifferentDatabasesAreDifferent(t *testing.T) {
	run := compositeServer(t)
	run("old", "MATCH (n) SET n = {} CREATE (n)-[:R]->(:Movie)")
	run("new", "MATCH (n) SET n = {} CREATE (n)-[:R]->(:Movie)")
	nodes := "CYPHER 25 CALL () { USE films.old MATCH (x) RETURN x UNION ALL USE films.new MATCH (x) RETURN x } "
	relationships := "CYPHER 25 CALL () { USE films.old MATCH ()-[x]->() RETURN x UNION ALL USE films.new MATCH ()-[x]->() RETURN x } "
	paths := "CYPHER 25 CALL () { USE films.old MATCH x = ()-->() RETURN x UNION ALL USE films.new MATCH x = ()-->() RETURN x } "
	for _, test := range []struct{ query, want string }{
		{nodes + "RETURN count(x), count(DISTINCT x)", "4 4"},
		{nodes + "WITH DISTINCT x RETURN count(x)", "4"},
		{nodes + "WITH x, count(*) AS n RETURN collect(n)", "[1 1 1 1]"},
		{nodes + "WITH collect(x) AS l RETURN l[0] = l[2], l[0] <> l[2], l[0] IN l[1..], l[0] IN l, l[0] = l[0]", "false true false true true"},
		{relationships + "RETURN count(x), count(DISTINCT x)", "2 2"},
		{relationships + "WITH collect(x) AS l RETURN l[0] = l[1], l[0] = l[0]", "false true"},
		{paths + "RETURN count(x), count(DISTINCT x)", "2 2"},
		{paths + "WITH collect(x) AS l RETURN l[0] = l[1], l[0] = l[0]", "false true"},
		// A later part of the query knows the node again.
		{"CYPHER 25 CALL () { USE films.new MATCH (x)-->() RETURN x } CALL (x) { USE films.new MATCH (y) WHERE y = x RETURN count(y) AS n } RETURN n", "1"},
		{"CYPHER 25 CALL () { USE films.old MATCH (x)-->() RETURN x } CALL (x) { USE films.new MATCH (y) WHERE y = x RETURN count(y) AS n } RETURN n", "0"},
	} {
		if got := run("films", test.query); got != test.want {
			t.Errorf("%s: %s, want %s", test.query, got, test.want)
		}
	}
}

// A part of a query on one database neither finds nor changes a node of
// another one. It can read its properties.
func TestNodesStayInTheirDatabase(t *testing.T) {
	run := compositeServer(t)
	run("old", "MATCH (n) CREATE (n)-[:R]->(:Movie {title: 'M'})")
	run("new", "MATCH (n) CREATE (n)-[:R]->(:Movie {title: 'D'})")
	before := run("old", "MATCH (n) RETURN n") + run("new", "MATCH (n) RETURN n")
	const refused = "Neo4jError: Neo.ClientError.Statement.EntityNotFound (Node with id 0 belongs to another database than the one that this part of the query changes)"
	for part, want := range map[string]string{
		"MATCH (x) RETURN count(x) AS n":                                        "0",
		"MATCH (x)-->(y) RETURN count(y) AS n":                                  "0",
		"MATCH (y)<--(x) RETURN count(y) AS n":                                  "0",
		"MATCH (y)-[*0..2]-(x) RETURN count(y) AS n":                            "0",
		"MATCH p = shortestPath((x)-[*]-(y {title: 'D'})) RETURN count(p) AS n": "0",
		"MATCH p = ANY SHORTEST (x)--+(y) RETURN count(p) AS n":                 "0",
		"MATCH (y), (x) RETURN count(y) AS n":                                   "0",
		"OPTIONAL MATCH (x)-->(y) RETURN count(y) AS n":                         "0",
		"RETURN COUNT { (x)-->() } AS n":                                        "0",
		"RETURN EXISTS { (x)-->() } AS n":                                       "false",
		"RETURN size([(x)-->(y) | y]) AS n":                                     "0",
		"MATCH (y) WHERE y.title <> x.title RETURN count(y) AS n":               "2",
		"UNWIND [x] AS z MATCH (z)-->(y) RETURN count(y) AS n":                  "0",
		"CALL { WITH x RETURN x.title AS n } RETURN n":                          "Metropolis",
		"SET x.bad = 1 RETURN 1 AS n":                                           refused,
		"SET x += {bad: 1} RETURN 1 AS n":                                       refused,
		"SET x = {} RETURN 1 AS n":                                              refused,
		"SET x:Bad RETURN 1 AS n":                                               refused,
		"REMOVE x.title RETURN 1 AS n":                                          refused,
		"REMOVE x:Movie RETURN 1 AS n":                                          refused,
		"DETACH DELETE x RETURN 1 AS n":                                         refused,
		"CREATE (x)-[:BAD]->(:Bad) RETURN 1 AS n":                               refused,
		"MERGE (x)-[:BAD]->(:Bad) RETURN 1 AS n":                                refused,
		"FOREACH (z IN [x] | SET z.bad = 1) RETURN 1 AS n":                      refused,
	} {
		query := "CYPHER 25 CALL () { USE films.old MATCH (x {title: 'Metropolis'}) RETURN x } CALL (x) { USE films.new " + part + " } RETURN n"
		if got := run("films", query); got != want {
			t.Errorf("%s: %s, want %s", part, got, want)
		}
	}
	if after := run("old", "MATCH (n) RETURN n") + run("new", "MATCH (n) RETURN n"); after != before {
		t.Errorf("the databases have changed from %s to %s", before, after)
	}
}

// The nodes of a relationship are in its database too.
func TestRelationshipsStayInTheirDatabase(t *testing.T) {
	run := compositeServer(t)
	run("old", "MATCH (n) CREATE (n)-[:R {from: 'old'}]->(:Movie {title: 'M'})")
	run("new", "MATCH (n) CREATE (n)-[:R {from: 'new'}]->(:Movie {title: 'D'})")
	before := run("new", "MATCH p = ()-->() RETURN p")
	const refused = "Neo4jError: Neo.ClientError.Statement.EntityNotFound (Relationship with id 0 belongs to another database than the one that this part of the query changes)"
	for part, want := range map[string]string{
		"RETURN r.from AS n":                      "old",
		"RETURN startNode(r).title AS n":          "<nil>",
		"RETURN endNode(r).title AS n":            "<nil>",
		"MATCH ()-[r]->() RETURN count(r) AS n":   "0",
		"MATCH ()-[r]->() RETURN collect(r) AS n": "[]",
		"MATCH ()-[q]->() RETURN q = r AS n":      "false",
		"SET r.bad = 1 RETURN 1 AS n":             refused,
		"REMOVE r.from RETURN 1 AS n":             refused,
		"DELETE r RETURN 1 AS n":                  refused,
	} {
		query := "CALL () { USE films.old MATCH ()-[r]->() RETURN r } CALL (r) { USE films.new " + part + " } RETURN n"
		if got := run("films", query); got != want {
			t.Errorf("%s: %s, want %s", part, got, want)
		}
	}
	if after := run("new", "MATCH p = ()-->() RETURN p"); after != before {
		t.Errorf("the database has changed from %s to %s", before, after)
	}
}

// A transaction of a subquery reads its imported nodes again, but not from
// another database.
func TestTransactionsKeepNodesOfOtherDatabases(t *testing.T) {
	run := compositeServer(t)
	const imported = "CALL () { USE films.old MATCH (x) RETURN x } "
	for _, test := range [][2]string{
		{imported + "CALL (x) { USE films.new CREATE (:Copy {title: x.title}) } IN TRANSACTIONS RETURN x.title AS n", "Metropolis"},
		{imported + "CALL (x) { USE films.new MATCH (c:Copy) RETURN c.title + x.title AS n } IN TRANSACTIONS RETURN n", "MetropolisMetropolis"},
		{imported + "CALL (x) { USE films.new MATCH (y:Movie) WHERE y = x RETURN count(y) AS n } IN TRANSACTIONS RETURN n", "0"},
		{imported + "CALL (x) { USE films.new MATCH (x)-[r]-() RETURN count(r) AS n } IN TRANSACTIONS RETURN n", "0"},
		{imported + "CALL (x) { USE films.new DETACH DELETE x } IN TRANSACTIONS ON ERROR CONTINUE REPORT STATUS AS s RETURN s.committed AS n", "false"},
	} {
		if got := run("films", test[0]); got != test[1] {
			t.Errorf("%s: %s, want %s", test[0], got, test[1])
		}
	}
	if got := run("new", "MATCH (n:Movie) RETURN n.title"); got != "Dune" {
		t.Errorf("films.new has %s, want Dune", got)
	}
}
