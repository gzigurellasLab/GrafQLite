package db

import (
	"errors"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

const (
	callFailed    = "Neo.ClientError.Procedure.ProcedureCallFailed"
	indexNotFound = "Neo.ClientError.Schema.IndexNotFound"
	wrongType     = "Neo.ClientError.Statement.TypeError"
)

// testIndexQueryErrors runs a procedure with arguments that it rejects. The
// message for Cypher 5 is that of the Java exception.
func testIndexQueryErrors(t *testing.T, d *DB, tests []indexQueryError) {
	t.Helper()
	for _, test := range tests {
		procedure, _, _ := strings.Cut(test.call, "(")
		code, message := test.code, test.message
		if code == "" {
			code, message = callFailed, "Failed to invoke procedure `"+procedure+"`: Caused by: "+test.exception
		}
		for prefix, want := range map[string][2]string{
			"CYPHER 5 CALL ":  {callFailed, "Failed to invoke procedure `" + procedure + "`: Caused by: " + test.exception},
			"CYPHER 25 CALL ": {code, message},
		} {
			_, err := d.Query(prefix + test.call)
			var failed *cypher.IndexError
			if !errors.As(err, &failed) || failed.Code != want[0] || failed.Message != want[1] {
				t.Errorf("%s%s\n got %v\nwant %s %s", prefix, test.call, err, want[0], want[1])
			}
		}
	}
}

type indexQueryError struct{ call, exception, code, message string }

// The errors are those of Neo4j 5.26 for Cypher 5, and of 2026.11 for Cypher 25.
func TestErrorsOfVectorQueries(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	const options = " OPTIONS {indexConfig: {`vector.dimensions`: 2, `vector.similarity_function`: 'cosine'}}"
	for _, query := range []string{
		"CREATE VECTOR INDEX nodes FOR (n:X) ON (n.v)" + options,
		"CREATE VECTOR INDEX rels FOR ()-[r:R]-() ON (r.v)" + options,
		"CREATE VECTOR INDEX near FOR (n:Near) ON (n.v)" + strings.Replace(options, "cosine", "euclidean", 1),
		"CREATE (:Near {v: [1.0, 2.0]})",
	} {
		mustQuery(t, d, query)
	}
	const (
		illegal   = "java.lang.IllegalArgumentException: "
		null      = "java.lang.NullPointerException: "
		positive  = illegal + "'numberOfNearestNeighbours' must be positive"
		neighbors = "'numberOfNearestNeighbours' must be between 1 and 2147483647 inclusively"
		notVector = "'query' must be a non-null numerical array"
		values    = "Vector must only contain finite values, and have positive and finite l2-norm. Provided: "
	)
	testIndexQueryErrors(t, d, []indexQueryError{
		{"db.index.vector.queryNodes('nope', 1, [1.0])", illegal + "There is no such vector schema index: nope", indexNotFound, "No such index 'nope'"},
		{"db.index.vector.queryRelationships('nope', 1, [1.0])", illegal + "There is no such vector schema index: nope", indexNotFound, "No such index 'nope'"},
		{"db.index.vector.queryNodes(null, 0, 'x')", null + "'indexName' must not be null", argumentError, "'indexName' must not be null"},
		{"db.index.vector.queryNodes('nodes', null, 'x')", null + "'numberOfNearestNeighbours' must not be null", argumentError, "'numberOfNearestNeighbours' must not be null"},
		{"db.index.vector.queryNodes('nope', 1, null)", null + "'query' must not be null", argumentError, "'query' must not be null"},
		{"db.index.vector.queryNodes('nope', 0, [1.0])", positive, argumentError, neighbors},
		{"db.index.vector.queryRelationships('rels', -5, [])", positive, argumentError, neighbors},
		{"db.index.vector.queryNodes('nodes', 3000000000, [1.0, 2.0])", "java.lang.ArithmeticException: integer overflow", argumentError, neighbors},
		{"db.index.vector.queryNodes('nope', 1, 'x')", illegal + notVector, wrongType, notVector},
		{"db.index.vector.queryNodes('rels', 1, [1.0])",
			illegal + "The 'rels' index (Index( name='rels', type='VECTOR', schema=()-[:R {v}]-() )) is an index on RELATIONSHIP, so it cannot be queried for nodes.", argumentError,
			"The 'rels' index (Index( name='rels', type='VECTOR', schema=()-[:R {v}]-() )) is an index on RELATIONSHIP, so it cannot be queried for nodes."},
		{"db.index.vector.queryRelationships('nodes', 1, [1.0])",
			illegal + "The 'nodes' index (Index( name='nodes', type='VECTOR', schema=(:X {v}) )) is an index on NODE, so it cannot be queried for relationships.", argumentError,
			"The 'nodes' index (Index( name='nodes', type='VECTOR', schema=(:X {v}) )) is an index on NODE, so it cannot be queried for relationships."},
		{"db.index.vector.queryNodes('nodes', 1, ['a'])", illegal + "Index query vector has 1 dimensions, but indexed vectors have 2.", wrongType,
			"Vector index 'nodes' has a configured dimensionality of 2, but the provided vector has dimension 1."},
		{"db.index.vector.queryNodes('nodes', 1, [0, 0.0])", illegal + values + "SequenceValueVectorCandidate[sequence=List{Long(0), Double(0.000000e+00)}]", argumentError,
			values + "List{Long(0), Double(0.000000e+00)}"},
		{"db.index.vector.queryNodes('nodes', 1, ['a', null])", illegal + values + `SequenceValueVectorCandidate[sequence=List{String("a"), NO_VALUE}]`, argumentError,
			values + `List{String("a"), NO_VALUE}`},
		{"db.index.vector.queryNodes('nodes', 1, [1, 0.0 / 0.0])", illegal + values + "SequenceValueVectorCandidate[sequence=List{Long(1), Double(NaN)}]", argumentError,
			values + "List{Long(1), Double(NaN)}"},
		{"db.index.vector.queryNodes('near', 1, [1, 1e300])", illegal + "Vector must only contain finite values. Provided: SequenceValueVectorCandidate[sequence=List{Long(1), Double(1.000000e+300)}]", argumentError,
			"Vector must only contain finite values. Provided: List{Long(1), Double(1.000000e+300)}"},
	})
	for _, query := range []string{
		"CALL db.index.vector.queryNodes('near', 1, [0, 0]) YIELD node RETURN node",
		"CALL db.index.vector.queryNodes('nodes', 1, [1e30, 1e30])",
		"CALL db.index.vector.queryNodes('nodes', 2147483647, [1e-30, 1e-30])",
		"UNWIND [] AS x CALL db.index.vector.queryNodes('nope', 1, [1.0]) YIELD node RETURN node",
		"EXPLAIN CALL db.index.vector.queryNodes('nope', 1, [1.0])",
	} {
		mustQuery(t, d, query)
	}
	// SEARCH has the same errors of the vector. A null has no neighbors.
	for vector, want := range map[string][2]string{
		"[1.0]":      {wrongType, "Vector index 'near' has a configured dimensionality of 2, but the provided vector has dimension 1."},
		"[1, 1e300]": {argumentError, "Vector must only contain finite values. Provided: List{Long(1), Double(1.000000e+300)}"},
	} {
		_, err := d.Query("CYPHER 25 MATCH (n:Near) SEARCH n IN (VECTOR INDEX near FOR " + vector + " LIMIT 1) RETURN n")
		var failed *cypher.IndexError
		if !errors.As(err, &failed) || failed.Code != want[0] || failed.Message != want[1] {
			t.Errorf("SEARCH for %s: %v", vector, err)
		}
	}
	result, err := d.Query("CYPHER 25 MATCH (n:Near) SEARCH n IN (VECTOR INDEX near FOR null LIMIT 1) RETURN n")
	if err != nil || len(result.Rows) != 0 {
		t.Errorf("SEARCH for null: %v, %v", result, err)
	}
}
