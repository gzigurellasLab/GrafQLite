package db

import (
	"errors"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// The errors are those of Neo4j 5.26 for Cypher 5, and of 2026.11 for Cypher 25.
func TestErrorsOfProcedures(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	mustQuery(t, d, "CREATE INDEX known FOR (n:A) ON (n.a)")
	mustQuery(t, d, "CALL db.awaitIndex('known')")
	mustQuery(t, d, "CALL db.resampleIndex('known')")
	const (
		invalid  = "Neo.ClientError.General.InvalidArguments"
		sections = ", known sections are [GRAPH COUNTS, TOKENS, QUERIES]"
		direct   = " does not have to be explicitly collected, it can always be directly retrieved."
		setNode  = "Failed to invoke procedure `db.create.setNodeVectorProperty`: Caused by: "
		infinite = "Vector must only contain finite values. Provided: "
	)
	for query, want := range map[string][2]string{
		"CALL db.awaitIndex('nope')":                                                                   {indexNotFound, "No such index 'nope'"},
		"CALL db.awaitIndex(null, 1)":                                                                  {indexNotFound, "No such index 'null'"},
		"CALL db.resampleIndex('nope')":                                                                {indexNotFound, "No such index 'nope'"},
		"CALL db.stats.retrieve('no')":                                                                 {invalid, "Unknown section 'no'" + sections},
		"CALL db.stats.collect('META')":                                                                {invalid, "Unknown section 'META'" + sections},
		"CALL db.stats.stop('TOKENS')":                                                                 {invalid, "Section 'TOKENS'" + direct},
		"CALL db.stats.clear('GRAPH COUNTS')":                                                          {invalid, "Section 'GRAPH COUNTS'" + direct},
		"CALL db.stats.retrieve(null)":                                                                 {callFailed, "Failed to invoke procedure `db.stats.retrieve`: Caused by: java.lang.NullPointerException: 'section' must not be null"},
		"CALL db.stats.retrieveAllAnonymized(null)":                                                    {invalid, "Graph token must be a non-empty string"},
		"CALL db.create.setNodeVectorProperty(null, null, null)":                                       {callFailed, setNode + "java.lang.NullPointerException: 'node' must not be null"},
		"CREATE (n) WITH n CALL db.create.setNodeVectorProperty(n, null, [1]) RETURN 1":                {callFailed, setNode + "java.lang.NullPointerException: 'key' must not be null"},
		"CREATE (n) WITH n CALL db.create.setNodeVectorProperty(n, 'v', null) RETURN 1":                {callFailed, setNode + "java.lang.NullPointerException: 'vector' must not be null"},
		"CREATE (n) WITH n CALL db.create.setNodeVectorProperty(n, 'v', 'a') RETURN 1":                 {callFailed, setNode + "java.lang.IllegalArgumentException: 'vector' must be a non-null numerical array"},
		"CREATE (n) WITH n CALL db.create.setNodeVectorProperty(n, '', [1]) RETURN 1":                  {callFailed, setNode + "org.neo4j.internal.kernel.api.exceptions.schema.IllegalTokenNameException: '' is not a valid token name. Token names cannot be empty or contain any null-bytes."},
		"CYPHER 25 CREATE (n) WITH n CALL db.create.setNodeVectorProperty(n, 'v', []) RETURN 1":        {argumentError, infinite + "List{}"},
		"CYPHER 25 CREATE (n) WITH n CALL db.create.setNodeVectorProperty(n, 'v', [1e300]) RETURN 1":   {argumentError, infinite + "List{Double(1.000000e+300)}"},
		"CYPHER 25 CREATE (n) WITH n CALL db.create.setNodeVectorProperty(n, 'v', [1, null]) RETURN 1": {argumentError, infinite + "List{Long(1), NO_VALUE}"},
		"CYPHER 5 CREATE (n) WITH n CALL db.create.setNodeVectorProperty(n, 'v', ['a']) RETURN 1":      {callFailed, setNode + "java.lang.IllegalArgumentException: " + "Vector must only contain finite values. Provided: SequenceValueVectorCandidate[sequence=List{String(\"a\")}]"},
	} {
		_, err := d.Query(query)
		var failed *cypher.IndexError
		if !errors.As(err, &failed) || failed.Code != want[0] || failed.Message != want[1] {
			t.Errorf("%s\n got %v\nwant %s %s", query, err, want[0], want[1])
		}
	}
	mustQuery(t, d, "CREATE (n) WITH n CALL db.create.setNodeVectorProperty(n, ' ', [0, 0]) RETURN 1")
	if result, err := d.Query("CALL db.stats.retrieve('queries')"); err != nil || len(result.Rows) != 0 {
		t.Errorf("queries without a collection: %v, %v", result, err)
	}
}
