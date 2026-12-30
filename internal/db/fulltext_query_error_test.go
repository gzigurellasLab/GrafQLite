package db

import (
	"errors"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// The errors are those of Neo4j 5.26 for Cypher 5, and of 2026.11 for Cypher 25.
func TestErrorsOfFulltextQueries(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	for _, query := range []string{
		"CREATE FULLTEXT INDEX nodes FOR (n:X|Y) ON EACH [n.a, n.b]",
		"CREATE FULLTEXT INDEX rels FOR ()-[r:R]-() ON EACH [r.a]",
		"CREATE INDEX range FOR (n:X) ON (n.a)",
		"CREATE (:X {a: 'x'})",
	} {
		mustQuery(t, d, query)
	}
	const (
		illegal  = "java.lang.IllegalArgumentException: "
		negative = "java.lang.IllegalStateException: "
	)
	testIndexQueryErrors(t, d, []indexQueryError{
		{call: "db.index.fulltext.queryNodes('nope', null)", exception: illegal + "There is no such fulltext schema index: nope"},
		{call: "db.index.fulltext.queryNodes('range', 'x', {limit: -1})", exception: illegal + "There is no such fulltext schema index: range"},
		{call: "db.index.fulltext.queryNodes(null, 'x')", exception: illegal + "There is no such fulltext schema index: null"},
		{call: "db.index.fulltext.queryRelationships('nope', 'x')", exception: illegal + "There is no such fulltext schema index: nope"},
		{call: "db.index.fulltext.queryNodes('rels', '', {limit: -1})",
			exception: illegal + "The 'rels' index (Index( name='rels', type='FULLTEXT', schema=()-[:R {a}]-() )) is an index on RELATIONSHIP, so it cannot be queried for nodes."},
		{call: "db.index.fulltext.queryRelationships('nodes', 'x')",
			exception: illegal + "The 'nodes' index (Index( name='nodes', type='FULLTEXT', schema=(:X|Y {a, b}) )) is an index on NODE, so it cannot be queried for relationships."},
		{call: "db.index.fulltext.queryNodes('nodes', 'x', {limit: -1, skip: -2, analyzer: 'foo'})", exception: negative + "Skip argument cannot be negative: -2."},
		{call: "db.index.fulltext.queryRelationships('rels', 'x', {limit: -1})", exception: negative + "Limit argument cannot be negative: -1."},
		{"db.index.fulltext.queryNodes('nodes', '', {analyzer: 'foo'})",
			"java.lang.RuntimeException: Could not create fulltext analyzer: foo. Could not find service provider org.neo4j.graphdb.schema.AnalyzerProvider[foo]",
			argumentError, "No such full-text analyzer: 'foo'."},
		{call: "db.index.fulltext.queryNodes('nodes', null)", exception: "java.lang.NullPointerException: 'queryString' must not be null"},
		{call: "db.index.fulltext.queryNodes('nodes', 'x', null)", exception: "java.lang.NullPointerException: 'options' must not be null"},
		{call: "db.index.fulltext.queryNodes('nodes', ' ')", exception: "java.lang.RuntimeException: Could not parse the given fulltext search query: ' '."},
		{call: "db.index.fulltext.queryNodes('nodes', 'a AND')", exception: "java.lang.RuntimeException: Could not parse the given fulltext search query: 'a AND'."},
	})
	// Options of another type do nothing.
	for _, options := range []string{"{}", "{limit: 'a', skip: 1.5, analyzer: 1, other: 2}", "{limit: null, skip: null, analyzer: null}"} {
		result, err := d.Query("CALL db.index.fulltext.queryNodes('nodes', 'x', " + options + ")")
		if err != nil || len(result.Rows) != 1 {
			t.Errorf("options %s: %v, %v", options, result, err)
		}
	}
	const search = "CYPHER 25 MATCH (n:X) SEARCH n IN (FULLTEXT INDEX nodes FOR "
	for query, want := range map[string]string{
		"'x' WITH ANALYZER 'foo'": "No such full-text analyzer: 'foo'.",
		"'(a'":                    "Could not parse the given fulltext search query: '(a'.",
		"''":                      "Could not parse the given fulltext search query: ''.",
	} {
		_, err := d.Query(search + query + " LIMIT 1) RETURN n")
		var failed *cypher.IndexError
		if !errors.As(err, &failed) || failed.Code != argumentError || failed.Message != want {
			t.Errorf("SEARCH for %s: %v", query, err)
		}
	}
	if result, err := d.Query(search + "null LIMIT 1) RETURN n"); err != nil || len(result.Rows) != 0 {
		t.Errorf("SEARCH for null: %v, %v", result, err)
	}
}
