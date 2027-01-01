package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestFormsOfUse(t *testing.T) {
	for query, want := range map[string]string{
		"USE neo4j RETURN 1":                              "neo4j",
		"USE GRAPH neo4j RETURN 1":                        "neo4j",
		"USE GRAPH `a b` RETURN 1":                        "a b",
		"USE GRAPH graph RETURN 1":                        "graph",
		"USE GRAPH other.graph RETURN 1":                  "other.graph",
		"USE GRAPH.x RETURN 1":                            "GRAPH.x",
		"USE GRAPH RETURN 1":                              "GRAPH",
		"USE `GRAPH` MATCH (n) RETURN n":                  "GRAPH",
		"USE (neo4j) RETURN 1":                            "neo4j",
		"USE ((neo4j)) RETURN 1":                          "neo4j",
		"USE GRAPH (neo4j) RETURN 1":                      "neo4j",
		"USE GRAPH graph.byName('other') RETURN 1":        "other",
		"USE (graph.byName('other')) RETURN 1":            "other",
		"CYPHER 25 USE GRAPH other LET x = 1 RETURN x":    "other",
		"USE GRAPH other CREATE INDEX FOR (n:A) ON (n.x)": "other",
	} {
		_, use, after, found := SplitUse(query)
		name, err := use.Database(nil)
		if !found || err != nil || name != want || after == "" {
			t.Errorf("%s: database %q, rest %q, %v; want %q", query, name, after, err, want)
		}
	}
	for query, message := range map[string]string{
		"USE 1.5 RETURN 1": "Invalid input '1.5': expected an identifier, '(' or 'GRAPH'",
		"USE":              "Invalid input '': expected an identifier, '(' or 'GRAPH'",
	} {
		if _, err := Parse(query); err == nil || err.Error() != "cypher: "+message {
			t.Errorf("%s: %v, want %s", query, err, message)
		}
	}
	if rows := run(t, graph.New(), "CYPHER 25 RETURN 1 AS graph").Rows; len(rows) != 1 {
		t.Error("graph is not a reserved word")
	}
}
