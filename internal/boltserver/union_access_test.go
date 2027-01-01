package boltserver

import (
	"strings"
	"testing"
)

// Each part of a UNION needs the privileges on its own graph.
func TestAccessInUnionParts(t *testing.T) {
	run := compositeServer(t)
	const title = "MATCH (m:Movie) RETURN m.title AS t"
	const year = "MATCH (m:Movie) RETURN m.year AS t"
	for _, test := range []struct{ query, want string }{
		{title + " UNION USE new " + title, "Metropolis, Dune"},
		{"ann> " + title + " UNION USE old " + title, "Metropolis"},
		{"ann> " + title + " UNION USE neo4j RETURN 'x' AS t", "Metropolis, x"},
		{"bob> " + title + " UNION ALL USE new " + title, "<nil>, Dune"},
		{"bob> USE new " + title + " UNION ALL USE old " + title, "Dune, <nil>"},
		{"bob> " + year + " UNION ALL USE new " + year, "1927, <nil>"},
		{"bob> USE new " + year + " UNION ALL USE old " + year + " UNION ALL USE neo4j RETURN 0 AS t", "<nil>, 1927, 0"},
		{"bob> CALL { USE new " + title + " } RETURN t", "Dune"},
		{"bob> CALL { USE new " + year + " } RETURN t", "<nil>"},
	} {
		if got := run("old", test.query); got != test.want {
			t.Errorf("%s: %s; want %s", test.query, got, test.want)
		}
	}
	for _, query := range []string{
		title + " UNION USE new " + title,
		title + " UNION USE films.new " + title,
		"RETURN 1 AS t UNION USE films.old " + title + " UNION USE films.new " + title,
		"CYPHER 25 {" + title + "} UNION {USE neo4j " + title + " UNION USE films.new " + title + "}",
		"PROFILE " + title + " UNION USE new " + title,
		"EXPLAIN " + title + " UNION USE new " + title,
	} {
		if got := run("old", "ann> "+query); !strings.Contains(got, "Security.Forbidden (ACCESS on database") {
			t.Errorf("%s: %s", query, got)
		}
	}
}
