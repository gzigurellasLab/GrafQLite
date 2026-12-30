package db

import (
	"errors"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// The errors are those of Neo4j 2026.11. It finds them before it runs the
// query, so also with EXPLAIN and without rows to search.
func TestIndexOfSearch(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	for _, query := range []string{
		"CREATE INDEX range FOR (n:X) ON (n.a)",
		"CREATE TEXT INDEX text FOR (n:X) ON (n.a)",
		"CREATE VECTOR INDEX nodes FOR (n:X) ON (n.v) OPTIONS {indexConfig: {`vector.dimensions`: 2, `vector.similarity_function`: 'cosine'}}",
		"CREATE VECTOR INDEX rels FOR ()-[r:R]-() ON (r.v) OPTIONS {indexConfig: {`vector.dimensions`: 2, `vector.similarity_function`: 'cosine'}}",
		"CREATE FULLTEXT INDEX words FOR (n:X) ON EACH [n.t]",
	} {
		mustQuery(t, d, query)
	}
	const (
		notFound = "Neo.ClientError.Schema.IndexNotFound"
		argument = "Neo.ClientError.Statement.ArgumentError"
		typed    = "Neo.ClientError.Statement.TypeError"
		missing  = "22N69: The index 'nope' does not exist."
	)
	for _, test := range []struct{ query, code, message string }{
		{"MATCH (n) SEARCH n IN (VECTOR INDEX nope FOR [1.0] LIMIT 1) RETURN n", notFound, missing},
		{"MATCH (n) SEARCH n IN (VECTOR INDEX nope FOR [1.0] WHERE n.a = 1 LIMIT 1) RETURN n", notFound, missing},
		{"MATCH (n) SEARCH n IN (FULLTEXT INDEX nope FOR 'x' LIMIT 1) RETURN n", notFound, missing},
		{"MATCH (n) SEARCH n IN (FULLTEXT INDEX $name FOR 'x' LIMIT 1) RETURN n", notFound, missing},
		{"EXPLAIN MATCH (n) SEARCH n IN (VECTOR INDEX nope FOR [1.0] LIMIT 1) RETURN n", notFound, missing},
		{"UNWIND [] AS x CALL (x) { MATCH (n) SEARCH n IN (VECTOR INDEX nope FOR [1.0] LIMIT 1) RETURN n } RETURN n", notFound, missing},
		{"MATCH (n) RETURN n UNION MATCH (n) SEARCH n IN (VECTOR INDEX nope FOR [1.0] LIMIT 1) RETURN n", notFound, missing},
		{"MATCH (n) SEARCH n IN (VECTOR INDEX range FOR [1.0] LIMIT 1) RETURN n", argument, "22NCG: Expected the index `range` to be a vector index but was a range index."},
		{"MATCH (n) SEARCH n IN (VECTOR INDEX text FOR [1.0] LIMIT 1) RETURN n", argument, "22NCG: Expected the index `text` to be a vector index but was a text index."},
		{"MATCH (n) SEARCH n IN (VECTOR INDEX words FOR [1.0] LIMIT 1) RETURN n", argument, "22NCG: Expected the index `words` to be a vector index but was a fulltext index."},
		{"MATCH (n) SEARCH n IN (FULLTEXT INDEX nodes FOR 'x' LIMIT 1) RETURN n", argument, "22NCG: Expected the index `nodes` to be a fulltext index but was a vector index."},
		{"MATCH (n) SEARCH n IN (VECTOR INDEX rels FOR [1.0, 2.0] LIMIT 1) RETURN n", typed, "22N01: Expected the value `n` to be of type RELATIONSHIP, but was of type NODE."},
		{"MATCH ()-[r]->() SEARCH r IN (VECTOR INDEX nodes FOR [1.0, 2.0] LIMIT 1) RETURN r", typed, "22N01: Expected the value `r` to be of type NODE, but was of type RELATIONSHIP."},
	} {
		_, err := d.QueryParams("CYPHER 25 "+test.query, map[string]any{"name": "nope"})
		var search *cypher.IndexError
		if !errors.As(err, &search) || search.Code != test.code || search.Message != test.message {
			t.Errorf("%s: got %v, want %s %s", test.query, err, test.code, test.message)
		}
	}
	for _, query := range []string{
		"MATCH (n) SEARCH n IN (VECTOR INDEX nodes FOR [1.0, 2.0] LIMIT 1) RETURN n",
		"MATCH ()-[r]->() SEARCH r IN (VECTOR INDEX rels FOR [1.0, 2.0] LIMIT 1) RETURN r",
		"MATCH (n) SEARCH n IN (FULLTEXT INDEX words FOR 'x' LIMIT 1) RETURN n",
	} {
		mustQuery(t, d, "CYPHER 25 "+query)
	}
}
