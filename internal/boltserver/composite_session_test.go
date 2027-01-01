package boltserver

import (
	"strings"
	"testing"
)

func TestSessionsOnCompositeDatabases(t *testing.T) {
	run := compositeServer(t)
	for _, test := range []struct{ query, want string }{
		{"RETURN 1 AS one", "1"},
		{"USE films RETURN 1 AS one", "1"},
		{"USE films.old MATCH (m:Movie) RETURN m.title", "Metropolis"},
		{"USE films.old MATCH (m:Movie) RETURN m.title AS t UNION USE films.new MATCH (m:Movie) RETURN m.title AS t", "Metropolis, Dune"},
		{"UNWIND graph.names() AS g CALL (g) { USE graph.byName(g) MATCH (m:Movie) RETURN m.title AS t } RETURN t ORDER BY t", "Dune, Metropolis"},
		{"UNWIND ['films.old', 'films.new'] AS g CALL { USE graph.byName(g) MATCH (m:Movie) RETURN m } RETURN m.title AS t", "Metropolis, Dune"},
		{"CALL { USE films.old MATCH (m:Movie) RETURN m.year AS y } CALL (y) { USE films.new MATCH (m:Movie) WHERE m.year >= y RETURN m.title AS t } RETURN y, t", "1927 Dune"},
		{"USE films.new CREATE (:Movie {title: 'Dune: Part Two', year: 2024})", ""},
		{"USE films.new MATCH (m:Movie) RETURN count(*)", "2"},
		{"MATCH (m:Movie) RETURN count(*)", "0"},
		{"CALL dbms.routing.getRoutingTable({}, 'films') YIELD servers RETURN [s IN servers | s.role] AS roles", "[WRITE READ ROUTE]"},
		{"eve> USE films.new MATCH (m:Movie {year: 2024}) SET m.title = 'Dune 2' RETURN m.title", "Dune 2"},
		{"eve> USE films.new MATCH (m:Movie {title: 'Dune 2'}) SET m['year'] = 2025 RETURN m.year", "2025"},
		{"eve> CALL { USE films.new CREATE (m:Movie {title: 'Tron'}) RETURN m.title AS t } RETURN t", "Tron"},
		{"RETURN COUNT { USE films.old MATCH (m:Movie) } AS n", "1"},
		{"CYPHER 25 WHEN true THEN USE films.old MATCH (m:Movie) RETURN m.title AS t", "Metropolis"},
		{"SHOW DATABASES YIELD name, type WHERE type = 'composite' RETURN name", "films"},
		{"SHOW TRANSACTIONS YIELD database RETURN database", "films"},
		{"SHOW FUNCTIONS YIELD name WHERE name = 'toUpper' RETURN name", "toUpper"},
		{"SHOW INDEXES YIELD name RETURN count(*)", "0"},
		{"CALL db.info() YIELD name RETURN name", "films"},
		{"RETURN graph.names()", "[films.new films.old]"},
		{"ann> USE films.old MATCH (m:Movie) RETURN m.title", "Metropolis"},
		{"ann> CALL { USE films.old MATCH (m:Movie) RETURN m.title AS t } RETURN t", "Metropolis"},
	} {
		if got := run("films", test.query); got != test.want {
			t.Errorf("%s: %s; want %s", test.query, got, test.want)
		}
	}
	for _, query := range []string{
		"CREATE (:Movie)",
		"USE films MERGE (m:Movie) RETURN m",
		"CREATE INDEX FOR (m:Movie) ON (m.title)",
		"CREATE CONSTRAINT FOR (m:Movie) REQUIRE m.title IS UNIQUE",
		"CALL db.createLabel('Movie')",
	} {
		if got := run("films", query); !strings.Contains(got, "A composite database stores no data") {
			t.Errorf("%s: %s", query, got)
		}
	}
	for _, query := range []string{
		"eve> USE films.new CREATE (m:Film {title: 'Alien'})",
		"eve> CALL { USE films.new CREATE (m:Film {title: 'Alien'}) RETURN m } RETURN m",
		"ann> USE films.new MATCH (m:Movie) RETURN m.title",
		"ann> CALL { USE films.new MATCH (m:Movie) RETURN m.title AS t } RETURN t",
		"ann> USE films.old MATCH (m:Movie) RETURN m.title AS t UNION USE films.new MATCH (m:Movie) RETURN m.title AS t",
	} {
		if got := run("films", query); !strings.Contains(got, "Neo4jError") || strings.Contains(got, "films not found") {
			t.Errorf("%s: %s", query, got)
		}
	}
}
