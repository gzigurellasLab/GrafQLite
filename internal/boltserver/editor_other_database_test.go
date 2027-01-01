package boltserver

import (
	"strings"
	"testing"
)

// An editor can write with the labels, types and property keys of a database,
// but cannot add others. What counts is the database that CALL { USE } writes to.
func TestEditorNamesInOtherDatabases(t *testing.T) {
	run := compositeServer(t)
	run("new", "CREATE (:Studio {city: 'Burbank'})")
	for _, test := range []struct{ query, want string }{
		{"eve> CALL { USE new CREATE (s:Studio {city: 'Rome'}) RETURN s.city AS t } RETURN t", "Rome"},
		{"eve> CALL { USE new CREATE (s:Studio) SET s['city'] = 'Paris' RETURN s.city AS t } RETURN t", "Paris"},
		{"eve> CALL { USE new CREATE (s:Studio {city: 'Bonn'}) RETURN s.city AS t } CREATE (m:Movie {title: t}) RETURN m.title", "Bonn"},
		{"eve> CYPHER 25 WHEN true THEN USE new CREATE (s:Studio {city: 'Oslo'}) RETURN s.city AS t", "Oslo"},
		{"eve> USE new MATCH (s:Studio {city: 'Oslo'}) SET s['city'] = 'Bergen' RETURN s.city AS t", "Bergen"},
		{"eve> USE films.new MATCH (s:Studio {city: 'Bergen'}) SET s['city'] = 'Malmo' RETURN s.city AS t", "Malmo"},
		{"eve> UNWIND ['Lodz'] AS c CALL (c) { USE new CREATE (s:Studio {city: c}) } IN TRANSACTIONS RETURN c", "Lodz"},
	} {
		if got := run("old", test.query); got != test.want {
			t.Errorf("%s: %s; want %s", test.query, got, test.want)
		}
	}
	for _, query := range []string{
		"CALL { USE old CREATE (s:Studio) RETURN s } RETURN s",
		"CALL { USE old CREATE (s:Movie {city: 'Rome'}) RETURN s } RETURN s",
		"CALL { USE old MATCH (m:Movie) SET m['city'] = 'Rome' RETURN m } RETURN m",
		"CALL { USE old MATCH (m:Movie) SET m:$('Studio') RETURN m } RETURN m",
		"UNWIND [1] AS c CALL (c) { USE old CREATE (s:Studio) } IN TRANSACTIONS RETURN c",
		"CALL { USE old RETURN 1 AS x } CREATE (:Film) RETURN x",
		"USE old MATCH (m:Movie) SET m['city'] = 'Rome' RETURN m",
		"CYPHER 25 WHEN true THEN USE old CREATE (s:Studio)",
		"CYPHER 25 WHEN true THEN CREATE (:Film)",
		"CYPHER 25 WHEN false THEN CREATE (:Studio) ELSE CREATE (:Studio {size: 1})",
		"CYPHER 25 RETURN 1 AS x NEXT CREATE (:Film)",
		"CYPHER 25 CALL () { WHEN true THEN CREATE (:Studio)-[:OWNS]->(:Movie) }",
		"CYPHER 25 {CREATE (:Film)}",
	} {
		if got := run("new", "eve> "+query); !strings.Contains(got, "Security.Forbidden") {
			t.Errorf("%s: %s", query, got)
		}
	}
	if got := run("old", "MATCH (n) WHERE n:Studio OR n.city IS NOT NULL RETURN count(*)"); got != "0" {
		t.Errorf("the editor made %s nodes with new names", got)
	}
}
